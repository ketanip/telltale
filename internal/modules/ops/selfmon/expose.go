package selfmon

import (
	"sort"
	"time"

	"github.com/ketanip/telltale/internal/server"
)

// Metrics returns the extra /metrics samples from the latest tick. Wire: Config.Metrics = append(a.metrics(), mon.Metrics()...).
func (m *Monitor) Metrics() []server.Metric {
	m.mu.Lock()
	s, alerts := m.last, m.alerts
	active := 0
	for _, c := range m.checks {
		if c.Active {
			active++
		}
	}
	m.mu.Unlock()
	g := func(name, help string, v float64) server.Metric {
		return server.Metric{Name: name, Help: help, Type: "gauge", Value: v}
	}
	ms := []server.Metric{
		g("telltale_db_size_bytes", "Size of the main database file.", float64(s.DBSizeBytes)),
		g("telltale_db_wal_size_bytes", "Size of the database write-ahead log.", float64(s.WALSizeBytes)),
		g("telltale_ingest_queue_fill_ratio", "Ingest queue fill, 0 to 1.", s.QueueFill()),
		g("telltale_go_goroutines", "Goroutines.", float64(s.Goroutines)),
		g("telltale_go_heap_alloc_bytes", "Heap bytes in use.", float64(s.HeapAllocBytes)),
		g("telltale_go_sys_bytes", "Memory obtained from the OS.", float64(s.SysBytes)),
		g("telltale_selfmon_alerts_active", "Self-monitoring checks that are failing now.", float64(active)),
		{Name: "telltale_selfmon_alerts_total", Help: "Internal alerts raised since start.", Type: "counter", Value: float64(alerts)},
	}
	if s.DiskKnown {
		ms = append(ms,
			g("telltale_disk_free_bytes", "Free space on the data directory's disk.", float64(s.DiskFreeBytes)),
			g("telltale_disk_free_ratio", "Free space over total on the data directory's disk, 0 to 1.", s.DiskFreeRatio()))
	}
	if s.NotifyKnown {
		ms = append(ms,
			g("telltale_notifications_backlog", "Notifications waiting to be delivered.", float64(s.Notify.Backlog)),
			server.Metric{Name: "telltale_notifications_failed_total", Help: "Notification deliveries given up on.", Type: "counter", Value: float64(s.Notify.Failed)})
	}
	if s.Backup.Enabled {
		if !s.Backup.LastSyncedAt.IsZero() {
			ms = append(ms, g("telltale_backup_lag_seconds", "Age of the newest change on the backup replica.", s.BackupLag.Seconds()))
		}
		if !s.Backup.VerifyAt.IsZero() {
			ok := 0.0
			if s.Backup.VerifyOK {
				ok = 1
			}
			ms = append(ms,
				g("telltale_backup_last_verify_ok", "1 when the latest test restore passed, 0 when it failed.", ok),
				g("telltale_backup_last_verify_timestamp_seconds", "When the latest test restore ran (Unix seconds).", float64(s.Backup.VerifyAt.Unix())))
		}
	}
	return ms
}

// CheckStatus is one check in Status.
type CheckStatus struct {
	Name      string     `json:"name"`
	Active    bool       `json:"active"`
	Severity  string     `json:"severity,omitempty"`
	Message   string     `json:"message,omitempty"`
	Since     *time.Time `json:"since,omitempty"`
	LastAlert *time.Time `json:"last_alert,omitempty"`
}

// Status is the JSON health report for an API operation.
type Status struct {
	Healthy  bool          `json:"healthy"`
	Enabled  bool          `json:"enabled"`
	Sample   Snapshot      `json:"sample"`
	Backup   *BackupStatus `json:"backup,omitempty"`
	Checks   []CheckStatus `json:"checks"`
	Reporter bool          `json:"reporting_enabled"`
}

// BackupStatus is the backup part of Status.
type BackupStatus struct {
	LagSeconds   float64    `json:"lag_seconds"`
	LastSyncedAt *time.Time `json:"last_synced_at,omitempty"`
	VerifyAt     *time.Time `json:"last_verify_at,omitempty"`
	VerifyOK     bool       `json:"last_verify_ok"`
}

// Status returns the latest sample and every check's state, checks sorted by name.
func (m *Monitor) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Healthy: true, Enabled: m.cfg.Enabled, Sample: m.last, Reporter: m.cfg.ReportToDSN != "", Checks: []CheckStatus{}}
	for name, c := range m.checks {
		cs := CheckStatus{Name: name, Active: c.Active}
		if c.Active {
			st.Healthy = false
			cs.Severity, cs.Message = c.Severity, c.Message
			since := c.Since
			cs.Since = &since
		}
		if !c.LastAlert.IsZero() {
			la := c.LastAlert
			cs.LastAlert = &la
		}
		st.Checks = append(st.Checks, cs)
	}
	sort.Slice(st.Checks, func(i, j int) bool { return st.Checks[i].Name < st.Checks[j].Name })
	if b := m.last.Backup; b.Enabled {
		bs := &BackupStatus{LagSeconds: m.last.BackupLag.Seconds(), VerifyOK: b.VerifyOK}
		if !b.LastSyncedAt.IsZero() {
			t := b.LastSyncedAt
			bs.LastSyncedAt = &t
		}
		if !b.VerifyAt.IsZero() {
			t := b.VerifyAt
			bs.VerifyAt = &t
		}
		st.Backup = bs
	}
	return st
}
