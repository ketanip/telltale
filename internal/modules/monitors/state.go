package monitors

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// outcome applies one finished result (ok, error, missed, timeout) to m's health counters and status.
// It returns the domain event to publish when the monitor goes from ok to failing or back, or nil.
// Failure thresholds count consecutive failures of any kind; the failing status is the latest kind.
func outcome(m *Monitor, result string, at time.Time, reason string, checkInID int64, expected time.Time) eventbus.Event {
	prev := m.Status
	if !m.Active() {
		return nil
	}
	base := MonitorEvent{MonitorID: m.ID, ProjectID: m.ProjectID, Slug: m.Slug, Name: m.Name, Kind: m.Kind,
		PrevStatus: prev, CheckInID: checkInID, ExpectedAt: expected, Reason: reason, At: at}
	if result == CheckInOK {
		m.ConsecutiveFailures = 0
		m.ConsecutiveSuccesses++
		if m.Failing() && m.ConsecutiveSuccesses >= m.RecoveryThreshold {
			m.Status = StatusOK
			base.Status = StatusOK
			return MonitorRecovered{base}
		}
		return nil
	}
	m.ConsecutiveSuccesses = 0
	m.ConsecutiveFailures++
	if m.Failing() {
		m.Status = result // stays failing; the newest kind is shown
		return nil
	}
	if m.ConsecutiveFailures < m.FailureThreshold {
		return nil
	}
	m.Status = result
	base.Status = result
	base.Failures = m.ConsecutiveFailures
	switch result {
	case CheckInMissed:
		return MonitorMissed{base}
	case CheckInTimeout:
		return MonitorTimeout{base}
	default:
		return MonitorFailed{base}
	}
}

// --- persistence helpers shared by the service, the check-in handler and the scheduler ---------------

const monitorCols = `id, project_id, slug, name, kind, status, schedule_type, schedule_crontab, schedule_interval,
	schedule_unit, timezone, checkin_margin, max_runtime, failure_threshold, recovery_threshold,
	consecutive_failures, consecutive_successes, last_checkin_at, last_checkin_status, next_expected_at,
	next_due_at, uptime_url, uptime_method, uptime_expected_status, uptime_timeout_ms, uptime_follow_redirects,
	uptime_last_result, ping_token, badge_token, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scanMonitor(r scanner) (*Monitor, error) {
	var m Monitor
	var crontab, unit, lastStatus, upURL, upMethod, ping sql.NullString
	var interval, lastAt, nextExp, nextDue, upStatus, upTimeout sql.NullInt64
	var follow int64
	var lastResult string
	var created, updated int64
	if err := r.Scan(&m.ID, &m.ProjectID, &m.Slug, &m.Name, &m.Kind, &m.Status, &m.Schedule.Type, &crontab, &interval,
		&unit, &m.Timezone, &m.CheckinMargin, &m.MaxRuntime, &m.FailureThreshold, &m.RecoveryThreshold,
		&m.ConsecutiveFailures, &m.ConsecutiveSuccesses, &lastAt, &lastStatus, &nextExp, &nextDue,
		&upURL, &upMethod, &upStatus, &upTimeout, &follow, &lastResult, &ping, &m.BadgeToken, &created, &updated); err != nil {
		return nil, err
	}
	m.Schedule.Crontab, m.Schedule.Value, m.Schedule.Unit = crontab.String, interval.Int64, unit.String
	m.LastCheckInAt, m.NextExpectedAt, m.NextDueAt = msPtr(lastAt), msPtr(nextExp), msPtr(nextDue)
	m.LastCheckInStatus = lastStatus.String
	m.PingToken = ping.String
	if upURL.Valid {
		m.Uptime = &Uptime{URL: upURL.String, Method: upMethod.String, ExpectedStatus: int(upStatus.Int64),
			Timeout: time.Duration(upTimeout.Int64) * time.Millisecond, FollowRedirects: follow == 1}
	}
	_ = json.Unmarshal([]byte(lastResult), &m.UptimeLastResult)
	m.CreatedAt, m.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return &m, nil
}

func msPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64).UTC()
	return &t
}

func ptrMs(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func getMonitor(ctx context.Context, q bun.IDB, where string, args ...any) (*Monitor, error) {
	m, err := scanMonitor(q.QueryRowContext(ctx, `SELECT `+monitorCols+` FROM monitors WHERE `+where, args...))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return m, err
}

// saveState writes the health fields of m (status, counters, last check-in, next slot, uptime result).
func saveState(ctx context.Context, tx bun.IDB, m *Monitor, now time.Time) error {
	res, err := json.Marshal(m.UptimeLastResult)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE monitors SET status = ?, consecutive_failures = ?, consecutive_successes = ?,
		last_checkin_at = ?, last_checkin_status = ?, next_expected_at = ?, next_due_at = ?, uptime_last_result = ?,
		updated_at = ? WHERE id = ?`,
		m.Status, m.ConsecutiveFailures, m.ConsecutiveSuccesses, ptrMs(m.LastCheckInAt), nullStr(m.LastCheckInStatus),
		ptrMs(m.NextExpectedAt), ptrMs(m.NextDueAt), string(res), now.UnixMilli(), m.ID)
	if err != nil {
		return fmt.Errorf("save monitor state: %w", err)
	}
	return nil
}

// recordStatusChange writes the activity entry of a health status change made by the system (D18).
func recordStatusChange(ctx context.Context, tx bun.IDB, now time.Time, actorName string, m *Monitor, prev, reason string) error {
	if prev == m.Status {
		return nil
	}
	d := map[string]any{"slug": m.Slug, "previous_status": prev, "status": m.Status}
	if reason != "" {
		d["reason"] = reason
	}
	return activity.Record(ctx, tx, now, activity.SystemActor(actorName), activity.Entry{Action: "monitor.status",
		TargetType: "monitor", TargetID: m.ID, ProjectID: m.ProjectID, Details: d})
}

// advance sets the next expected slot after t (never moving it backwards) and the due time.
func advance(m *Monitor, t time.Time) {
	if !m.Active() || m.Kind == KindUptime {
		return
	}
	next := m.Schedule.Next(t, m.location())
	if next.IsZero() {
		return
	}
	if m.NextExpectedAt != nil && m.NextExpectedAt.After(next) {
		next = *m.NextExpectedAt
	}
	due := next.Add(m.margin())
	m.NextExpectedAt, m.NextDueAt = &next, &due
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }
