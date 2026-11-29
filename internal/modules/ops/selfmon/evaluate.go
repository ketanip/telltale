package selfmon

import (
	"fmt"
	"time"

	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// riseWindow: a counter that rose keeps its check bad for this long, then the check recovers.
const riseWindow = 5 * time.Minute

// verdict is one check's result for this tick.
type verdict struct {
	bad      bool
	severity string
	message  string
}

// evaluate runs every check against snap (m.mu held) and returns the events to publish.
func (m *Monitor) evaluate(s Snapshot) []eventbus.Event {
	var out []eventbus.Event
	apply := func(name string, v verdict) {
		out = append(out, m.transition(name, v, s.At)...)
	}
	apply(CheckDisk, m.diskVerdict(s))
	apply(CheckQueue, m.queueVerdict(s))
	apply(CheckWriterFailures, m.riseVerdict(CheckWriterFailures, s.At, s.WriterFailed, func(p Snapshot) int64 { return p.WriterFailed },
		"the batch writer dropped events after failed writes"))
	apply(CheckOutcomeDrops, m.riseVerdict(CheckOutcomeDrops, s.At, s.OutcomeDropped+s.OutcomeFlushErrs,
		func(p Snapshot) int64 { return p.OutcomeDropped + p.OutcomeFlushErrs }, "outcome records were dropped or failed to save"))
	if s.NotifyKnown {
		apply(CheckNotificationBacklog, m.backlogVerdict(s))
		apply(CheckNotificationFailing, m.riseVerdict(CheckNotificationFailing, s.At, s.Notify.Failed,
			func(p Snapshot) int64 { return p.Notify.Failed }, "notifications could not be delivered"))
	}
	if s.Backup.Enabled {
		apply(CheckBackupLag, m.lagVerdict(s))
		apply(CheckBackupVerify, m.verifyVerdict(s))
	}
	return out
}

func (m *Monitor) diskVerdict(s Snapshot) verdict {
	if !s.DiskKnown {
		return verdict{}
	}
	freePct := 100 * s.DiskFreeRatio()
	freeMiB := float64(s.DiskFreeBytes) / (1 << 20)
	if freePct < m.cfg.MinFreeDiskPercent || freeMiB < float64(m.cfg.MinFreeDiskMiB) {
		return verdict{true, SeverityCritical, fmt.Sprintf("free disk space on the data directory is low: %.1f GiB free (%.1f%%); the limits are %.0f%% and %d MiB",
			freeMiB/1024, freePct, m.cfg.MinFreeDiskPercent, m.cfg.MinFreeDiskMiB)}
	}
	return verdict{}
}

func (m *Monitor) queueVerdict(s Snapshot) verdict {
	if s.QueueCap > 0 && s.QueueFill()*100 >= float64(m.cfg.QueueFullPercent) {
		if m.queueHigh.IsZero() {
			m.queueHigh = s.At
		}
		if s.At.Sub(m.queueHigh) >= m.cfg.QueueFullFor {
			return verdict{true, SeverityWarning, fmt.Sprintf("the ingest queue has been %.0f%% full (%d of %d) for %s; events may soon be refused",
				100*s.QueueFill(), s.QueueLen, s.QueueCap, s.At.Sub(m.queueHigh).Round(time.Second))}
		}
		return verdict{}
	}
	m.queueHigh = time.Time{}
	return verdict{}
}

// riseVerdict is bad while a cumulative counter rose within riseWindow.
func (m *Monitor) riseVerdict(name string, now time.Time, cur int64, get func(Snapshot) int64, what string) verdict {
	st := m.state(name)
	if m.prev != nil {
		if d := cur - get(*m.prev); d > 0 {
			st.LastRise = now
			st.Message = fmt.Sprintf("%s: %d more in the last check, %d since start", what, d, cur)
		}
	}
	if !st.LastRise.IsZero() && now.Sub(st.LastRise) < riseWindow {
		return verdict{true, SeverityWarning, st.Message}
	}
	return verdict{}
}

func (m *Monitor) backlogVerdict(s Snapshot) verdict {
	if s.Notify.Backlog >= m.cfg.NotificationBacklogMax {
		return verdict{true, SeverityWarning, fmt.Sprintf("%d notifications are waiting to be delivered (limit %d)", s.Notify.Backlog, m.cfg.NotificationBacklogMax)}
	}
	return verdict{}
}

func (m *Monitor) lagVerdict(s Snapshot) verdict {
	if s.Backup.LastSyncedAt.IsZero() {
		return verdict{}
	}
	if s.BackupLag > m.cfg.BackupLagMax {
		return verdict{true, SeverityCritical, fmt.Sprintf("the backup replica is %s behind (limit %s); the last sync was at %s",
			s.BackupLag.Round(time.Second), m.cfg.BackupLagMax, s.Backup.LastSyncedAt.UTC().Format(time.RFC3339))}
	}
	return verdict{}
}

func (m *Monitor) verifyVerdict(s Snapshot) verdict {
	if s.Backup.VerifyAt.IsZero() {
		return verdict{}
	}
	if !s.Backup.VerifyOK {
		note := s.Backup.VerifyNote
		if note == "" {
			note = "see the server log"
		}
		return verdict{true, SeverityCritical, fmt.Sprintf("the test restore of the backup at %s failed: %s", s.Backup.VerifyAt.UTC().Format(time.RFC3339), note)}
	}
	return verdict{}
}

func (m *Monitor) state(name string) *checkState {
	st := m.checks[name]
	if st == nil {
		st = &checkState{}
		m.checks[name] = st
	}
	return st
}

// transition moves a check to its new verdict and returns the events that follow: an alert on a new episode or
// after the cooldown, a recovery when an alerted check clears.
func (m *Monitor) transition(name string, v verdict, now time.Time) []eventbus.Event {
	st := m.state(name)
	switch {
	case v.bad:
		if !st.Active {
			st.Active, st.Since = true, now
		}
		st.Severity, st.Message = v.severity, v.message
		if st.Alerted && now.Sub(st.LastAlert) < m.cfg.Cooldown {
			return nil
		}
		st.Alerted, st.LastAlert = true, now
		m.alerts++
		m.log.Warn("self-monitor alert", "check", name, "severity", v.severity, "message", v.message)
		return []eventbus.Event{SelfMonitorAlert{Check: name, Severity: v.severity, Message: v.message, At: now}}
	case st.Active:
		alerted := st.Alerted
		st.Active, st.Alerted = false, false
		if !alerted {
			return nil
		}
		m.log.Info("self-monitor recovered", "check", name)
		return []eventbus.Event{SelfMonitorRecovered{Check: name, Message: "back to normal", At: now}}
	}
	return nil
}
