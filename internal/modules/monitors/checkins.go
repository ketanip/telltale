package monitors

import (
	"context"
	"database/sql"
	"encoding/hex"
	"math"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// CheckInHandler is the batch writer hook for check_in work units (errortracker.WriterDeps.CheckIns).
type CheckInHandler struct{ s *Service }

// CheckIns returns the errortracker.UnitHandler for check_in work units.
func (s *Service) CheckIns() CheckInHandler { return CheckInHandler{s} }

// HandleUnits implements errortracker.UnitHandler. It runs on the batch writer goroutine, once per batch:
// one transaction for every check-in of the batch, then the domain events. Per check-in it costs one
// monitor lookup (cached for the batch), at most one check-in lookup by its unique index, one write to
// check_ins and one to monitors.
func (h CheckInHandler) HandleUnits(ctx context.Context, units []ingest.WorkUnit) error {
	s := h.s
	type rejected struct {
		meta         ingest.UnitMeta
		slug, reason string
	}
	var rej []rejected
	var evs []eventbus.Event
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		rej, evs = rej[:0], evs[:0]
		now := s.clock.Now()
		b := &checkInBatch{tx: tx, now: now, monitors: map[monKey]*Monitor{}, dirty: map[int64]*Monitor{}, prev: map[int64]string{}}
		for _, u := range units {
			ci, ok := u.(*ingest.CheckInItem)
			if !ok {
				continue
			}
			m, reason, err := b.monitorFor(ctx, ci)
			if err != nil {
				return err
			}
			if reason != "" {
				rej = append(rej, rejected{ci.UnitMeta, ci.Record.MonitorSlug, reason})
				continue
			}
			ev, reason, err := b.apply(ctx, m, ci)
			if err != nil {
				return err
			}
			if reason != "" {
				rej = append(rej, rejected{ci.UnitMeta, ci.Record.MonitorSlug, reason})
			}
			if ev != nil {
				evs = append(evs, ev)
			}
		}
		return b.flush(ctx)
	})
	if err != nil {
		return err
	}
	for _, r := range rej {
		if s.rej != nil {
			s.rej.CheckInRejected(ctx, r.meta, r.slug, r.reason)
		} else {
			s.log.Debug("check-in not stored", "project_id", r.meta.ProjectID, "monitor_slug", r.slug, "reason", r.reason)
		}
	}
	s.publish(ctx, evs)
	return nil
}

type monKey struct {
	project int64
	slug    string
}

type checkInBatch struct {
	tx       bun.Tx
	now      time.Time
	monitors map[monKey]*Monitor
	dirty    map[int64]*Monitor
	prev     map[int64]string // status before this batch, for the activity entry
	reasons  map[int64]string
}

// monitorFor finds (or creates / updates from monitor_config) the check-in's monitor.
func (b *checkInBatch) monitorFor(ctx context.Context, ci *ingest.CheckInItem) (*Monitor, string, error) {
	k := monKey{ci.ProjectID, ci.Record.MonitorSlug}
	m, ok := b.monitors[k]
	if !ok {
		var err error
		m, err = getMonitor(ctx, b.tx, "project_id = ? AND slug = ?", k.project, k.slug)
		switch {
		case err == ErrNotFound:
			m = nil
		case err != nil:
			return nil, "", err
		}
		b.monitors[k] = m
	}
	in, hasConfig := configInput(ci.Record)
	if m == nil {
		if !hasConfig {
			return nil, RejectUnknownMonitor, nil
		}
		id, err := insertMonitor(ctx, b.tx, k.project, in, b.now)
		if err != nil {
			return nil, "", err
		}
		if m, err = getMonitor(ctx, b.tx, "id = ?", id); err != nil {
			return nil, "", err
		}
		b.monitors[k] = m
		if err := activity.Record(ctx, b.tx, b.now, activity.SystemActor(ActorIngest), activity.Entry{Action: "monitor.create",
			TargetType: "monitor", TargetID: id, ProjectID: k.project,
			Details: map[string]any{"slug": m.Slug, "kind": m.Kind, "source": "monitor_config"}}); err != nil {
			return nil, "", err
		}
		return m, "", nil
	}
	if m.Kind != KindCron {
		// Heartbeat and uptime monitors do not take SDK check-ins.
		return nil, RejectInvalid, nil
	}
	if hasConfig {
		// Upsert, as Sentry does: monitor_config replaces the schedule settings. Name and slug stay.
		in.Slug, in.Name = m.Slug, m.Name
		if changes := updateMonitor(m, in); len(changes) > 0 {
			if err := writeSettings(ctx, b.tx, m, b.now); err != nil {
				return nil, "", err
			}
			if err := activity.Record(ctx, b.tx, b.now, activity.SystemActor(ActorIngest), activity.Entry{Action: "monitor.update",
				TargetType: "monitor", TargetID: m.ID, ProjectID: m.ProjectID,
				Details: map[string]any{"slug": m.Slug, "changed": changes, "source": "monitor_config"}}); err != nil {
				return nil, "", err
			}
		}
	}
	if !m.Active() {
		return nil, RejectInactive, nil
	}
	return m, "", nil
}

// configInput turns an SDK monitor_config into an Input for a cron monitor. false = no usable config.
func configInput(r ingest.CheckInRecord) (Input, bool) {
	c := r.Config
	if c == nil {
		return Input{}, false
	}
	in := Input{Slug: r.MonitorSlug, Name: r.MonitorSlug, Kind: KindCron, Timezone: c.Timezone}
	switch c.ScheduleType {
	case ScheduleCrontab:
		in.Schedule = Schedule{Type: ScheduleCrontab, Crontab: c.ScheduleCrontab}
	case ScheduleInterval:
		in.Schedule = Schedule{Type: ScheduleInterval, Value: c.ScheduleInterval, Unit: c.ScheduleUnit}
	default:
		return Input{}, false
	}
	clampInt := func(p *int64, lo, hi int) int {
		if p == nil {
			return 0
		}
		return int(max(min(*p, int64(hi)), int64(lo)))
	}
	in.CheckinMargin = clampInt(c.CheckinMargin, 0, maxMinutes) // 0 = the default (1 minute, also the minimum)
	in.MaxRuntime = clampInt(c.MaxRuntime, 1, maxMinutes)
	in.FailureThreshold = clampInt(c.FailureIssueThreshold, 1, maxThreshold)
	in.RecoveryThreshold = clampInt(c.RecoveryThreshold, 1, maxThreshold)
	if _, err := time.LoadLocation(in.Timezone); err != nil {
		in.Timezone = "UTC"
	}
	if err := in.normalize(KindCron, time.Minute); err != nil {
		// An unusable config (bad crontab) is dropped; the check-in still counts for an existing monitor.
		return Input{}, false
	}
	return in, true
}

// apply stores one check-in and updates the monitor's health.
func (b *checkInBatch) apply(ctx context.Context, m *Monitor, ci *ingest.CheckInItem) (eventbus.Event, string, error) {
	r := ci.Record
	id, err := hex.DecodeString(r.CheckInID)
	if err != nil || len(id) != 16 {
		return nil, RejectInvalid, nil
	}
	received := ci.Received.UTC()
	if received.IsZero() {
		received = b.now
	}
	if _, ok := b.prev[m.ID]; !ok {
		b.prev[m.ID] = m.Status
	}
	var rowID, startedMs int64
	var status string
	err = b.tx.QueryRowContext(ctx, `SELECT id, status, started_at FROM check_ins WHERE monitor_id = ? AND check_in_id = ?`,
		m.ID, id).Scan(&rowID, &status, &startedMs)
	exists := err == nil
	if err != nil && err != sql.ErrNoRows {
		return nil, "", err
	}
	expected := ptrMs(m.NextExpectedAt)
	nowMs := b.now.UnixMilli()
	durMs := func() any {
		if r.Duration == nil {
			return nil
		}
		return int64(math.Round(*r.Duration * 1000))
	}

	var start time.Time
	switch r.Status {
	case CheckInProgress:
		if exists {
			return nil, "", nil // repeated in_progress: nothing new
		}
		if err := b.tx.QueryRowContext(ctx, `INSERT INTO check_ins (monitor_id, check_in_id, status, expected_at, started_at,
			created_at, updated_at) VALUES (?, ?, 'in_progress', ?, ?, ?, ?) RETURNING id`,
			m.ID, id, expected, received.UnixMilli(), nowMs, nowMs).Scan(&rowID); err != nil {
			return nil, "", err
		}
		start = received
		m.LastCheckInAt, m.LastCheckInStatus = &start, CheckInProgress
		advance(m, start)
		b.dirty[m.ID] = m
		return nil, "", nil
	case CheckInOK, CheckInError:
		if exists && status != CheckInProgress {
			return nil, "", nil // already finished (or timed out / missed by the server): first result wins
		}
		if exists {
			start = time.UnixMilli(startedMs).UTC()
			d := durMs()
			if d == nil {
				d = max(received.UnixMilli()-startedMs, 0)
			}
			if _, err := b.tx.ExecContext(ctx, `UPDATE check_ins SET status = ?, finished_at = ?, duration_ms = ?, updated_at = ?
				WHERE id = ?`, r.Status, max(received.UnixMilli(), startedMs), d, nowMs, rowID); err != nil {
				return nil, "", err
			}
		} else {
			start = received
			if r.Duration != nil {
				start = received.Add(-time.Duration(*r.Duration * float64(time.Second)))
			}
			if err := b.tx.QueryRowContext(ctx, `INSERT INTO check_ins (monitor_id, check_in_id, status, expected_at, started_at,
				finished_at, duration_ms, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
				m.ID, id, r.Status, expected, start.UnixMilli(), received.UnixMilli(), durMs(), nowMs, nowMs).Scan(&rowID); err != nil {
				return nil, "", err
			}
		}
		fin := received
		m.LastCheckInAt, m.LastCheckInStatus = &fin, r.Status
		advance(m, start)
		b.dirty[m.ID] = m
		reason := ""
		if r.Status == CheckInError {
			reason = "check-in reported error"
		}
		ev := outcome(m, r.Status, received, reason, rowID, time.Time{})
		if ev != nil {
			b.noteReason(m.ID, reason)
		}
		return ev, "", nil
	}
	return nil, RejectInvalid, nil
}

func (b *checkInBatch) noteReason(id int64, reason string) {
	if b.reasons == nil {
		b.reasons = map[int64]string{}
	}
	b.reasons[id] = reason
}

// flush writes the changed monitors and one activity entry per status change.
func (b *checkInBatch) flush(ctx context.Context) error {
	for id, m := range b.dirty {
		if err := saveState(ctx, b.tx, m, b.now); err != nil {
			return err
		}
		if err := recordStatusChange(ctx, b.tx, b.now, ActorIngest, m, b.prev[id], b.reasons[id]); err != nil {
			return err
		}
	}
	return nil
}
