package selfmon

import (
	"context"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Event topics.
const (
	TopicAlert     = "ops.self_monitor"
	TopicRecovered = "ops.self_monitor_recovered"
)

// Severity of an internal alert.
const (
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Check names.
const (
	CheckDisk                = "disk_space"
	CheckQueue               = "ingest_queue"
	CheckWriterFailures      = "writer_failures"
	CheckOutcomeDrops        = "outcome_drops"
	CheckNotificationBacklog = "notification_backlog"
	CheckNotificationFailing = "notification_failures"
	CheckBackupLag           = "backup_lag"
	CheckBackupVerify        = "backup_verify"
)

// SelfMonitorAlert is published when a check crosses its threshold (and again after the cooldown while it stays bad).
type SelfMonitorAlert struct {
	Check    string
	Severity string
	Message  string
	At       time.Time
}

// EventName implements eventbus.Event.
func (SelfMonitorAlert) EventName() string { return TopicAlert }

// SelfMonitorRecovered is published when a check that had alerted is healthy again.
type SelfMonitorRecovered struct {
	Check   string
	Message string
	At      time.Time
}

// EventName implements eventbus.Event.
func (SelfMonitorRecovered) EventName() string { return TopicRecovered }

// NotifyHealth is the delivery state of the notifications module, through a func in Sources.
type NotifyHealth struct {
	Backlog int   // deliveries waiting or retrying
	Failed  int64 // deliveries given up on, cumulative
}

// BackupHealth is what the backup service knows, through a func in Sources. Enabled false = backups are off.
type BackupHealth struct {
	Enabled      bool
	LastSyncedAt time.Time // newest change on the replica; zero = unknown (not checked)
	VerifyAt     time.Time // zero = no verification has run yet
	VerifyOK     bool
	VerifyNote   string // first problem when VerifyOK is false
}

// Sources are the inputs the composition root hands in. Nil funcs are skipped (their metrics read zero).
type Sources struct {
	DBPath  string // main database file; the WAL is DBPath+"-wal"
	DataDir string // free disk space is measured here

	Queue              func() (length, capacity int)
	WriterFailed       func() int64 // events dropped after failed writes (cumulative)
	OutcomeDropped     func() int64
	OutcomeFlushErrors func() int64
	Notifications      func() NotifyHealth
	Backup             func() BackupHealth
}

// Snapshot is one sample of everything.
type Snapshot struct {
	At               time.Time     `json:"at"`
	DBSizeBytes      int64         `json:"db_size_bytes"`
	WALSizeBytes     int64         `json:"wal_size_bytes"`
	DiskFreeBytes    uint64        `json:"disk_free_bytes"`
	DiskTotalBytes   uint64        `json:"disk_total_bytes"`
	DiskKnown        bool          `json:"disk_known"`
	QueueLen         int           `json:"queue_len"`
	QueueCap         int           `json:"queue_cap"`
	WriterFailed     int64         `json:"writer_failed_total"`
	OutcomeDropped   int64         `json:"outcomes_dropped_total"`
	OutcomeFlushErrs int64         `json:"outcomes_flush_errors_total"`
	Notify           NotifyHealth  `json:"notifications"`
	NotifyKnown      bool          `json:"-"`
	Backup           BackupHealth  `json:"-"`
	BackupLag        time.Duration `json:"-"`
	Goroutines       int           `json:"goroutines"`
	HeapAllocBytes   uint64        `json:"heap_alloc_bytes"`
	SysBytes         uint64        `json:"sys_bytes"`
}

// QueueFill is the ingest queue fill, 0 to 1.
func (s Snapshot) QueueFill() float64 {
	if s.QueueCap <= 0 {
		return 0
	}
	return float64(s.QueueLen) / float64(s.QueueCap)
}

// DiskFreeRatio is free space over total, 0 to 1 (1 when unknown).
func (s Snapshot) DiskFreeRatio() float64 {
	if !s.DiskKnown || s.DiskTotalBytes == 0 {
		return 1
	}
	return float64(s.DiskFreeBytes) / float64(s.DiskTotalBytes)
}

// Monitor samples and evaluates. Create with New, run with Run (or call Tick yourself in tests).
type Monitor struct {
	cfg config.SelfMonitoring
	src Sources
	bus eventbus.Publisher
	log *slog.Logger
	now func() time.Time

	mu        sync.Mutex
	last      Snapshot
	checks    map[string]*checkState
	prev      *Snapshot // previous sample, for rising counters
	queueHigh time.Time // when the queue first went above the threshold; zero = not high
	alerts    int64
}

type checkState struct {
	Active    bool
	Severity  string
	Message   string
	Since     time.Time
	LastAlert time.Time
	Alerted   bool // an alert event was published for the current episode
	LastRise  time.Time
}

// New builds a Monitor. bus may be nil (alerts are then only logged). now may be nil (time.Now).
func New(cfg config.SelfMonitoring, src Sources, bus eventbus.Publisher, log *slog.Logger, now func() time.Time) *Monitor {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Monitor{cfg: cfg, src: src, bus: bus, log: log, now: now, checks: map[string]*checkState{}}
}

// Run samples immediately and then every cfg.Interval until ctx ends. Checks and alerts run only when enabled.
func (m *Monitor) Run(ctx context.Context) {
	m.Tick(ctx)
	t := time.NewTicker(m.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Tick(ctx)
		}
	}
}

// Tick takes one sample and, when enabled, evaluates the checks.
func (m *Monitor) Tick(ctx context.Context) {
	snap := m.Collect()
	m.mu.Lock()
	m.last = snap
	var out []eventbus.Event
	if m.cfg.Enabled {
		out = m.evaluate(snap)
	}
	p := snap
	m.prev = &p
	m.mu.Unlock()
	if len(out) > 0 && m.bus != nil {
		if err := m.bus.Publish(ctx, out...); err != nil {
			m.log.Warn("self-monitor: publish failed", "err", err)
		}
	}
}

// Collect reads every source now.
func (m *Monitor) Collect() Snapshot {
	s := Snapshot{At: m.now()}
	if m.src.DBPath != "" {
		s.DBSizeBytes = fileSize(m.src.DBPath)
		s.WALSizeBytes = fileSize(m.src.DBPath + "-wal")
	}
	if m.src.DataDir != "" {
		if free, total, err := diskFree(m.src.DataDir); err == nil {
			s.DiskFreeBytes, s.DiskTotalBytes, s.DiskKnown = free, total, true
		}
	}
	if m.src.Queue != nil {
		s.QueueLen, s.QueueCap = m.src.Queue()
	}
	if m.src.WriterFailed != nil {
		s.WriterFailed = m.src.WriterFailed()
	}
	if m.src.OutcomeDropped != nil {
		s.OutcomeDropped = m.src.OutcomeDropped()
	}
	if m.src.OutcomeFlushErrors != nil {
		s.OutcomeFlushErrs = m.src.OutcomeFlushErrors()
	}
	if m.src.Notifications != nil {
		s.Notify, s.NotifyKnown = m.src.Notifications(), true
	}
	if m.src.Backup != nil {
		s.Backup = m.src.Backup()
		if s.Backup.Enabled && !s.Backup.LastSyncedAt.IsZero() {
			s.BackupLag = s.At.Sub(s.Backup.LastSyncedAt)
		}
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	s.Goroutines, s.HeapAllocBytes, s.SysBytes = runtime.NumGoroutine(), ms.HeapAlloc, ms.Sys
	return s
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}
