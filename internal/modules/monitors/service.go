package monitors

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// DB is the database the service needs; *db.DB satisfies it.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// Rejects is told about check-ins that were accepted by ingest but cannot be stored: an unknown monitor
// slug without monitor_config, or a paused / disabled monitor (ingest spec 7.2: the monitors module
// rejects unknown slugs and reports it). Optional; nil = counted and logged at debug.
type Rejects interface {
	CheckInRejected(ctx context.Context, meta ingest.UnitMeta, slug, reason string)
}

// Reject reasons.
const (
	RejectUnknownMonitor = "unknown_monitor"
	RejectInactive       = "monitor_inactive"
	RejectInvalid        = "invalid_check_in"
)

// Options configure the Service (from telltale.yml monitors:, mapped by wire.go). Zero values take the
// defaults of config.DefaultMonitors.
type Options struct {
	AllowPrivateTargets bool
	MaxUptimeMonitors   int
	UptimeConcurrency   int
	MaxUptimeTimeout    time.Duration
	CheckInRetention    time.Duration
	HeartbeatPerMinute  int
	// Tick is the scheduler period for missed / timeout detection (default 10s); UptimeTick the uptime
	// scheduler's (default 2s). Tests shorten them.
	Tick       time.Duration
	UptimeTick time.Duration
}

func (o Options) withDefaults() Options {
	if o.MaxUptimeMonitors <= 0 {
		o.MaxUptimeMonitors = 200
	}
	if o.UptimeConcurrency <= 0 {
		o.UptimeConcurrency = 8
	}
	if o.MaxUptimeTimeout <= 0 {
		o.MaxUptimeTimeout = 30 * time.Second
	}
	if o.CheckInRetention <= 0 {
		o.CheckInRetention = 90 * 24 * time.Hour
	}
	if o.HeartbeatPerMinute <= 0 {
		o.HeartbeatPerMinute = 60
	}
	if o.Tick <= 0 {
		o.Tick = 10 * time.Second
	}
	if o.UptimeTick <= 0 {
		o.UptimeTick = 2 * time.Second
	}
	return o
}

// Deps are the Service's ports. DB is required.
type Deps struct {
	DB        DB
	Clock     clock.Clock
	Publisher eventbus.Publisher // nil = events are not published
	Rejects   Rejects
	Logger    *slog.Logger
	// HTTPClient overrides the uptime client (tests). nil = a client with the SSRF guard of Options.
	HTTPClient HTTPDoer
}

// Activity actor names of the module's system actions (D18).
const (
	ActorIngest    = "ingest"    // monitors created / updated from SDK monitor_config, check-in status changes
	ActorScheduler = "monitors"  // missed, timeout, uptime status changes
	ActorHeartbeat = "heartbeat" // status changes caused by heartbeat pings
)

// Service is the monitors module.
type Service struct {
	db    DB
	clock clock.Clock
	pub   eventbus.Publisher
	rej   Rejects
	log   *slog.Logger
	opts  Options
	http  HTTPDoer

	pingMu sync.Mutex
	pings  map[string]*pingWindow

	inflightMu sync.Mutex
	inflight   map[int64]bool
}

// New returns the service.
func New(d Deps, o Options) *Service {
	if d.DB == nil {
		panic("monitors: New needs a DB")
	}
	o = o.withDefaults()
	s := &Service{db: d.DB, clock: d.Clock, pub: d.Publisher, rej: d.Rejects, log: d.Logger, opts: o,
		http: d.HTTPClient, pings: map[string]*pingWindow{}, inflight: map[int64]bool{}}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With("component", "monitors")
	if s.http == nil {
		s.http = NewUptimeClient(o.AllowPrivateTargets)
	}
	return s
}

func (s *Service) publish(ctx context.Context, evs []eventbus.Event) {
	if s.pub == nil || len(evs) == 0 {
		return
	}
	if err := s.pub.Publish(ctx, evs...); err != nil {
		s.log.Warn("monitor events not published", "count", len(evs), "err", err)
	}
}

// newToken returns 26 lowercase base32 characters (128 random bits).
func newToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// --- reads ---------------------------------------------------------------------------------------------

// Get returns a monitor by id.
func (s *Service) Get(ctx context.Context, id int64) (*Monitor, error) {
	return getMonitor(ctx, s.db.Read(), "id = ?", id)
}

// GetBySlug returns a project's monitor by slug.
func (s *Service) GetBySlug(ctx context.Context, projectID int64, slug string) (*Monitor, error) {
	return getMonitor(ctx, s.db.Read(), "project_id = ? AND slug = ?", projectID, slug)
}

// List returns a project's monitors by slug (projectID 0 = every project).
func (s *Service) List(ctx context.Context, projectID int64) ([]*Monitor, error) {
	q, args := `SELECT `+monitorCols+` FROM monitors ORDER BY project_id, slug`, []any{}
	if projectID > 0 {
		q, args = `SELECT `+monitorCols+` FROM monitors WHERE project_id = ? ORDER BY slug`, []any{projectID}
	}
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CheckIn is one stored check-in.
type CheckIn struct {
	ID         int64
	MonitorID  int64
	CheckInID  string // 32 hex; "" for pings and server-made rows
	Status     string
	ExpectedAt *time.Time
	StartedAt  time.Time
	FinishedAt *time.Time
	DurationMs *int64
}

// ListCheckIns lists a monitor's check-ins newest first. beforeStarted / beforeID are the started time and id of
// the last row of the previous page (beforeID 0 = first page); limit 0 = 50, at most 500.
func (s *Service) ListCheckIns(ctx context.Context, monitorID int64, beforeStarted time.Time, beforeID int64, limit int) ([]CheckIn, error) {
	if limit <= 0 {
		limit = defaultCheckInPage
	}
	limit = min(limit, maxCheckInPage)
	q := `SELECT id, monitor_id, hex(check_in_id), status, expected_at, started_at, finished_at, duration_ms
		FROM check_ins WHERE monitor_id = ?`
	args := []any{monitorID}
	if beforeID > 0 {
		q += ` AND (started_at, id) < (?, ?)`
		args = append(args, beforeStarted.UnixMilli(), beforeID)
	}
	q += ` ORDER BY started_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckIn
	for rows.Next() {
		var c CheckIn
		var hexID sql.NullString
		var exp, fin, dur sql.NullInt64
		var started int64
		if err := rows.Scan(&c.ID, &c.MonitorID, &hexID, &c.Status, &exp, &started, &fin, &dur); err != nil {
			return nil, err
		}
		c.CheckInID = strings.ToLower(hexID.String)
		c.ExpectedAt, c.FinishedAt = msPtr(exp), msPtr(fin)
		c.StartedAt = time.UnixMilli(started).UTC()
		if dur.Valid {
			d := dur.Int64
			c.DurationMs = &d
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UptimeBucket is one hour of uptime results.
type UptimeBucket struct {
	Start    time.Time
	Checks   int64
	Failures int64
	MeanMs   int64
}

// UptimeHistory returns the hourly uptime results of a monitor in [from, to).
func (s *Service) UptimeHistory(ctx context.Context, monitorID int64, from, to time.Time) ([]UptimeBucket, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT bucket_start, checks, failures, total_ms FROM uptime_hourly
		WHERE monitor_id = ? AND bucket_start >= ? AND bucket_start < ? ORDER BY bucket_start`,
		monitorID, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UptimeBucket
	for rows.Next() {
		var b UptimeBucket
		var start, total int64
		if err := rows.Scan(&start, &b.Checks, &b.Failures, &total); err != nil {
			return nil, err
		}
		b.Start = time.UnixMilli(start).UTC()
		b.MeanMs = total / b.Checks
		out = append(out, b)
	}
	return out, rows.Err()
}

// --- writes --------------------------------------------------------------------------------------------

// Create adds a monitor to a project. Uptime monitors run their first check soon after; cron and
// heartbeat monitors wait for their first check-in before misses count (as Sentry does).
func (s *Service) Create(ctx context.Context, actor activity.Actor, projectID int64, in Input) (*Monitor, error) {
	if err := in.normalize(in.Kind, s.opts.MaxUptimeTimeout); err != nil {
		return nil, err
	}
	now := s.clock.Now()
	var out *Monitor
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if in.Kind == KindUptime {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM monitors WHERE kind = 'uptime'`).Scan(&n); err != nil {
				return err
			}
			if n >= s.opts.MaxUptimeMonitors {
				return fmt.Errorf("%w: at most %d uptime monitors (telltale.yml monitors.max_uptime_monitors)", ErrLimit, s.opts.MaxUptimeMonitors)
			}
		}
		id, err := insertMonitor(ctx, tx, projectID, in, now)
		if err != nil {
			return err
		}
		m, err := getMonitor(ctx, tx, "id = ?", id)
		if err != nil {
			return err
		}
		out = m
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "monitor.create", TargetType: "monitor",
			TargetID: id, ProjectID: projectID, Details: map[string]any{"slug": m.Slug, "kind": m.Kind}})
	})
	return out, err
}

func insertMonitor(ctx context.Context, tx bun.IDB, projectID int64, in Input, now time.Time) (int64, error) {
	ms := now.UnixMilli()
	var url, method, timeout, expected, nextDue any
	follow := 1
	if u := in.Uptime; u != nil {
		url, method, timeout = u.URL, u.Method, u.Timeout.Milliseconds()
		if u.ExpectedStatus != 0 {
			expected = u.ExpectedStatus
		}
		if !u.FollowRedirects {
			follow = 0
		}
		nextDue = ms
	}
	var ping any
	if in.Kind == KindHeartbeat {
		ping = newToken()
	}
	var crontab, interval, unit any
	if in.Schedule.Type == ScheduleCrontab {
		crontab = in.Schedule.Crontab
	} else {
		interval, unit = in.Schedule.Value, in.Schedule.Unit
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO monitors (project_id, slug, name, kind, schedule_type, schedule_crontab,
		schedule_interval, schedule_unit, timezone, checkin_margin, max_runtime, failure_threshold, recovery_threshold,
		next_due_at, uptime_url, uptime_method, uptime_expected_status, uptime_timeout_ms, uptime_follow_redirects,
		ping_token, badge_token, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		projectID, in.Slug, in.Name, in.Kind, in.Schedule.Type, crontab, interval, unit, in.Timezone, in.CheckinMargin,
		in.MaxRuntime, in.FailureThreshold, in.RecoveryThreshold, nextDue, url, method, expected, timeout, follow,
		ping, newToken(), ms, ms).Scan(&id)
	if isUnique(err) {
		return 0, fmt.Errorf("%w: a monitor with slug %q already exists in this project", ErrConflict, in.Slug)
	}
	if err != nil && strings.Contains(err.Error(), "FOREIGN KEY") {
		return 0, fmt.Errorf("%w: project %d", ErrNotFound, projectID)
	}
	return id, err
}

// Update replaces a monitor's settings (the kind cannot change). A schedule change recomputes the next
// expected check-in from the last one.
func (s *Service) Update(ctx context.Context, actor activity.Actor, id int64, in Input) (*Monitor, error) {
	now := s.clock.Now()
	var out *Monitor
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		m, err := getMonitor(ctx, tx, "id = ?", id)
		if err != nil {
			return err
		}
		if err := in.normalize(m.Kind, s.opts.MaxUptimeTimeout); err != nil {
			return err
		}
		changes := updateMonitor(m, in)
		if len(changes) == 0 {
			out = m
			return nil
		}
		if err := writeSettings(ctx, tx, m, now); err != nil {
			return err
		}
		out = m
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "monitor.update", TargetType: "monitor",
			TargetID: id, ProjectID: m.ProjectID, Details: map[string]any{"slug": m.Slug, "changed": changes}})
	})
	return out, err
}

// updateMonitor copies in onto m and names the fields that changed.
func updateMonitor(m *Monitor, in Input) []string {
	var ch []string
	set := func(name string, changed bool) {
		if changed {
			ch = append(ch, name)
		}
	}
	set("slug", m.Slug != in.Slug)
	set("name", m.Name != in.Name)
	set("schedule", m.Schedule != in.Schedule)
	set("timezone", m.Timezone != in.Timezone)
	set("checkin_margin", m.CheckinMargin != in.CheckinMargin)
	set("max_runtime", m.MaxRuntime != in.MaxRuntime)
	set("failure_threshold", m.FailureThreshold != in.FailureThreshold)
	set("recovery_threshold", m.RecoveryThreshold != in.RecoveryThreshold)
	if m.Uptime != nil && in.Uptime != nil {
		set("uptime", *m.Uptime != *in.Uptime)
	}
	if len(ch) == 0 {
		return nil
	}
	reschedule := m.Schedule != in.Schedule || m.Timezone != in.Timezone || m.CheckinMargin != in.CheckinMargin
	m.Slug, m.Name, m.Schedule, m.Timezone = in.Slug, in.Name, in.Schedule, in.Timezone
	m.CheckinMargin, m.MaxRuntime, m.FailureThreshold, m.RecoveryThreshold = in.CheckinMargin, in.MaxRuntime, in.FailureThreshold, in.RecoveryThreshold
	if in.Uptime != nil {
		m.Uptime = in.Uptime
	}
	if reschedule && m.Active() && m.Kind != KindUptime && m.LastCheckInAt != nil {
		m.NextExpectedAt = nil
		advance(m, *m.LastCheckInAt)
	}
	return ch
}

func writeSettings(ctx context.Context, tx bun.IDB, m *Monitor, now time.Time) error {
	var crontab, interval, unit any
	if m.Schedule.Type == ScheduleCrontab {
		crontab = m.Schedule.Crontab
	} else {
		interval, unit = m.Schedule.Value, m.Schedule.Unit
	}
	var url, method, timeout, expected any
	follow := 1
	if u := m.Uptime; u != nil {
		url, method, timeout = u.URL, u.Method, u.Timeout.Milliseconds()
		if u.ExpectedStatus != 0 {
			expected = u.ExpectedStatus
		}
		if !u.FollowRedirects {
			follow = 0
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE monitors SET slug = ?, name = ?, schedule_type = ?, schedule_crontab = ?,
		schedule_interval = ?, schedule_unit = ?, timezone = ?, checkin_margin = ?, max_runtime = ?, failure_threshold = ?,
		recovery_threshold = ?, uptime_url = ?, uptime_method = ?, uptime_expected_status = ?, uptime_timeout_ms = ?,
		uptime_follow_redirects = ?, next_expected_at = ?, next_due_at = ?, updated_at = ? WHERE id = ?`,
		m.Slug, m.Name, m.Schedule.Type, crontab, interval, unit, m.Timezone, m.CheckinMargin, m.MaxRuntime,
		m.FailureThreshold, m.RecoveryThreshold, url, method, expected, timeout, follow,
		ptrMs(m.NextExpectedAt), ptrMs(m.NextDueAt), now.UnixMilli(), m.ID)
	if isUnique(err) {
		return fmt.Errorf("%w: a monitor with slug %q already exists in this project", ErrConflict, m.Slug)
	}
	return err
}

// Pause stops a monitor taking check-ins and raising alerts (status paused); Resume brings it back.
func (s *Service) Pause(ctx context.Context, actor activity.Actor, id int64) (bool, error) {
	return s.setOperatorState(ctx, actor, id, StatusPaused, "monitor.pause")
}

// Disable is Pause for a monitor that is kept for its history only (status disabled).
func (s *Service) Disable(ctx context.Context, actor activity.Actor, id int64) (bool, error) {
	return s.setOperatorState(ctx, actor, id, StatusDisabled, "monitor.disable")
}

// Resume makes a paused or disabled monitor active again with fresh health (status ok). Cron and
// heartbeat monitors wait for their next check-in; uptime monitors check soon.
func (s *Service) Resume(ctx context.Context, actor activity.Actor, id int64) (bool, error) {
	return s.setOperatorState(ctx, actor, id, StatusOK, "monitor.resume")
}

func (s *Service) setOperatorState(ctx context.Context, actor activity.Actor, id int64, status, action string) (bool, error) {
	now := s.clock.Now()
	changed := false
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		m, err := getMonitor(ctx, tx, "id = ?", id)
		if err != nil {
			return err
		}
		prev := m.Status
		if status == StatusOK {
			if m.Active() {
				return nil
			}
			m.Status, m.ConsecutiveFailures, m.ConsecutiveSuccesses = StatusOK, 0, 0
			m.NextExpectedAt, m.NextDueAt = nil, nil
			if m.Kind == KindUptime {
				t := now
				m.NextDueAt = &t
			}
		} else {
			if m.Status == status {
				return nil
			}
			m.Status, m.NextExpectedAt, m.NextDueAt = status, nil, nil
		}
		if err := saveState(ctx, tx, m, now); err != nil {
			return err
		}
		changed = true
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: action, TargetType: "monitor", TargetID: id,
			ProjectID: m.ProjectID, Details: map[string]any{"slug": m.Slug, "previous_status": prev}})
	})
	return changed, err
}

// Delete removes a monitor and its check-ins and uptime results. The activity log keeps its history.
func (s *Service) Delete(ctx context.Context, actor activity.Actor, id int64) error {
	now := s.clock.Now()
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		m, err := getMonitor(ctx, tx, "id = ?", id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitors WHERE id = ?`, id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "monitor.delete", TargetType: "monitor",
			TargetID: id, ProjectID: m.ProjectID, Details: map[string]any{"slug": m.Slug, "kind": m.Kind}})
	})
}

// RotateTokens replaces the badge token, and the ping token of a heartbeat monitor: old URLs stop working.
func (s *Service) RotateTokens(ctx context.Context, actor activity.Actor, id int64) (*Monitor, error) {
	now := s.clock.Now()
	var out *Monitor
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		m, err := getMonitor(ctx, tx, "id = ?", id)
		if err != nil {
			return err
		}
		var ping any
		if m.Kind == KindHeartbeat {
			ping = newToken()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE monitors SET badge_token = ?, ping_token = ?, updated_at = ? WHERE id = ?`,
			newToken(), ping, now.UnixMilli(), id); err != nil {
			return err
		}
		if out, err = getMonitor(ctx, tx, "id = ?", id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "monitor.rotate_tokens", TargetType: "monitor",
			TargetID: id, ProjectID: m.ProjectID, Details: map[string]any{"slug": m.Slug}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return out, err
}
