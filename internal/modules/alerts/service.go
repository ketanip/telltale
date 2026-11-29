package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

// Errors. Callers map them to HTTP/MCP codes.
var (
	ErrNotFound       = errors.New("alerts: not found")
	ErrInvalid        = errors.New("alerts: invalid request")
	ErrAgentForbidden = errors.New("alerts: agents may not do this (D16)")
)

// ActorName is the system actor of alert firing and escalation (D18).
const ActorName = "alerts"

// DefaultThrottle is used when no OrgSettings is wired.
const DefaultThrottle = 5 * time.Minute

// Deps are the service's dependencies. DB, Facts and Notifier are required.
type Deps struct {
	DB       *db.DB
	Clock    clock.Clock
	Logger   *slog.Logger
	Facts    IssueFacts
	Notifier Notifier
	Org      OrgSettings // nil = DefaultThrottle
	BaseURL  string      // config.BaseURL()
	// QueueSize bounds the signals waiting for the engine; 0 = 4,096. When full, new signals are dropped
	// with an error log rather than slowing the event bus (and with it the batch writer).
	QueueSize int
}

// Service owns alert rules, their state, per-issue mutes and the engine that evaluates them (engine.go).
// Rule and mute changes record activity with their actor; firing and escalation record activity as the
// system actor "alerts" (D18).
type Service struct {
	d   Deps
	db  *db.DB
	clk clock.Clock
	log *slog.Logger

	mu       sync.RWMutex
	cache    map[int64][]Rule // project → enabled rules; nil entry = not loaded
	sources  map[string]SourceFunc
	triggers map[string]bool
	queue    chan Signal
}

// New returns the service with the issue sources registered (sources.go).
func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Facts == nil || d.Notifier == nil {
		return nil, errors.New("alerts: DB, Facts and Notifier are required")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.QueueSize <= 0 {
		d.QueueSize = 4096
	}
	s := &Service{d: d, db: d.DB, clk: d.Clock, log: d.Logger, cache: map[int64][]Rule{},
		sources: map[string]SourceFunc{}, queue: make(chan Signal, d.QueueSize),
		triggers: map[string]bool{
			TriggerIssueCreated: true, TriggerIssueRegressed: true, TriggerIssueUnsnoozed: true, TriggerFrequency: true,
			TriggerUserCount: true, TriggerMonitorMissed: true, TriggerMonitorFailed: true, TriggerMonitorRecovered: true,
		}}
	s.registerIssueSources()
	return s, nil
}

// RegisterTrigger allows rules with a new trigger name (lower case, digits and _). Call before serving.
func (s *Service) RegisterTrigger(name string) {
	s.mu.Lock()
	s.triggers[name] = true
	s.mu.Unlock()
}

func (s *Service) now() time.Time { return s.clk.Now() }

func (s *Service) validActor(a activity.Actor) error {
	if err := a.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// invalidate drops the cached rules of a project.
func (s *Service) invalidate(projectID int64) {
	s.mu.Lock()
	delete(s.cache, projectID)
	s.mu.Unlock()
}

// ---- rows ----

const ruleCols = `id, project_id, name, trigger, trigger_config, filters, notify_assignee, notify_watchers, notify_owners,
	throttle_seconds, escalate_after_seconds, is_enabled, created_at, updated_at`

func scanRule(r interface{ Scan(...any) error }) (Rule, error) {
	var x Rule
	var cfg, filters string
	var na, nw, no, en int
	var thr, esc sql.NullInt64
	var created, updated int64
	if err := r.Scan(&x.ID, &x.ProjectID, &x.Name, &x.Trigger, &cfg, &filters, &na, &nw, &no, &thr, &esc, &en, &created, &updated); err != nil {
		return x, err
	}
	if err := json.Unmarshal([]byte(cfg), &x.Config); err != nil {
		return x, err
	}
	if err := json.Unmarshal([]byte(filters), &x.Filters); err != nil {
		return x, err
	}
	x.NotifyAssignee, x.NotifyWatchers, x.NotifyOwners, x.Enabled = na == 1, nw == 1, no == 1, en == 1
	if thr.Valid {
		v := int(thr.Int64)
		x.ThrottleSeconds = &v
	}
	if esc.Valid {
		v := int(esc.Int64)
		x.EscalateAfterSeconds = &v
	}
	x.CreatedAt, x.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return x, nil
}

func loadChannels(ctx context.Context, q bun.IDB, rules []Rule) error {
	for i := range rules {
		rows, err := q.QueryContext(ctx, `SELECT purpose, channel_id FROM alert_rule_channels WHERE rule_id = ? ORDER BY purpose, channel_id`, rules[i].ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p string
			var id int64
			if err := rows.Scan(&p, &id); err != nil {
				rows.Close()
				return err
			}
			if p == "notify" {
				rules[i].ChannelIDs = append(rules[i].ChannelIDs, id)
			} else {
				rules[i].EscalationChannelIDs = append(rules[i].EscalationChannelIDs, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func queryRules(ctx context.Context, q bun.IDB, where string, args ...any) ([]Rule, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+ruleCols+` FROM alert_rules `+where, args...)
	if err != nil {
		return nil, err
	}
	var out []Rule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, loadChannels(ctx, q, out)
}

func loadRule(ctx context.Context, q bun.IDB, id int64) (Rule, error) {
	rs, err := queryRules(ctx, q, `WHERE id = ?`, id)
	if err != nil {
		return Rule{}, err
	}
	if len(rs) == 0 {
		return Rule{}, fmt.Errorf("%w: alert rule %d", ErrNotFound, id)
	}
	return rs[0], nil
}

// GetRule returns one rule.
func (s *Service) GetRule(ctx context.Context, id int64) (Rule, error) {
	return loadRule(ctx, s.db.Read(), id)
}

// ListRules returns the rules of a project by name.
func (s *Service) ListRules(ctx context.Context, projectID int64) ([]Rule, error) {
	rs, err := queryRules(ctx, s.db.Read(), `WHERE project_id = ? ORDER BY name, id`, projectID)
	return rs, err
}

// ---- validation ----

func (s *Service) validate(ctx context.Context, r *Rule) error {
	r.Name = strings.TrimSpace(r.Name)
	if l := len([]rune(r.Name)); l < 1 || l > 100 {
		return fmt.Errorf("%w: name must be 1-100 characters", ErrInvalid)
	}
	s.mu.RLock()
	known := s.triggers[r.Trigger]
	s.mu.RUnlock()
	if !known {
		return fmt.Errorf("%w: unknown trigger %q", ErrInvalid, r.Trigger)
	}
	switch r.Trigger {
	case TriggerFrequency:
		if r.Config.Threshold < 1 || r.Config.WindowSeconds < MinWindowSeconds || r.Config.WindowSeconds > MaxWindowSeconds {
			return fmt.Errorf("%w: frequency needs threshold >= 1 and window_seconds between %d and %d", ErrInvalid, MinWindowSeconds, MaxWindowSeconds)
		}
	case TriggerUserCount:
		if r.Config.Threshold < 1 || r.Config.WindowSeconds != 0 {
			return fmt.Errorf("%w: user_count needs threshold >= 1 and no window", ErrInvalid)
		}
	default:
		if r.Config != (TriggerConfig{}) {
			return fmt.Errorf("%w: trigger %s takes no threshold or window", ErrInvalid, r.Trigger)
		}
	}
	f, err := r.Filters.clean()
	if err != nil {
		return err
	}
	r.Filters = f
	r.ChannelIDs, r.EscalationChannelIDs = dedupe(r.ChannelIDs), dedupe(r.EscalationChannelIDs)
	if len(r.ChannelIDs) > MaxChannelsPerRule || len(r.EscalationChannelIDs) > MaxChannelsPerRule {
		return fmt.Errorf("%w: at most %d channels", ErrInvalid, MaxChannelsPerRule)
	}
	if len(r.ChannelIDs) == 0 && !r.NotifyAssignee && !r.NotifyWatchers && !r.NotifyOwners {
		return fmt.Errorf("%w: a rule needs a channel or people to notify", ErrInvalid)
	}
	if (r.EscalateAfterSeconds == nil) != (len(r.EscalationChannelIDs) == 0) {
		return fmt.Errorf("%w: escalation needs both escalate_after_seconds and escalation channels", ErrInvalid)
	}
	if v := r.EscalateAfterSeconds; v != nil && (*v < 60 || *v > MaxWindowSeconds) {
		return fmt.Errorf("%w: escalate_after_seconds must be between 60 and %d", ErrInvalid, MaxWindowSeconds)
	}
	if v := r.ThrottleSeconds; v != nil && (*v < 0 || *v > MaxWindowSeconds) {
		return fmt.Errorf("%w: throttle_seconds must be between 0 and %d", ErrInvalid, MaxWindowSeconds)
	}
	missing, err := s.d.Notifier.ChannelsExist(ctx, append(slices.Clone(r.ChannelIDs), r.EscalationChannelIDs...))
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: unknown channels %v", ErrInvalid, missing)
	}
	return nil
}

func dedupe(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

func nullInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func writeChannels(ctx context.Context, tx bun.Tx, r Rule) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM alert_rule_channels WHERE rule_id = ?`, r.ID); err != nil {
		return err
	}
	for purpose, ids := range map[string][]int64{"notify": r.ChannelIDs, "escalate": r.EscalationChannelIDs} {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO alert_rule_channels (rule_id, purpose, channel_id) VALUES (?, ?, ?)`,
				r.ID, purpose, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func ruleDetails(r Rule) map[string]any {
	return map[string]any{"name": r.Name, "trigger": r.Trigger, "config": r.Config, "filters": r.Filters,
		"channels": r.ChannelIDs, "escalation_channels": r.EscalationChannelIDs, "notify_assignee": r.NotifyAssignee,
		"notify_watchers": r.NotifyWatchers, "notify_owners": r.NotifyOwners, "throttle_seconds": r.ThrottleSeconds,
		"escalate_after_seconds": r.EscalateAfterSeconds, "enabled": r.Enabled}
}

// ---- CRUD ----

// CreateRule validates and stores a rule.
func (s *Service) CreateRule(ctx context.Context, a activity.Actor, in RuleInput) (Rule, error) {
	if err := s.validActor(a); err != nil {
		return Rule{}, err
	}
	r := Rule{ProjectID: in.ProjectID, Name: in.Name, Trigger: in.Trigger, Config: in.Config, Filters: in.Filters,
		ChannelIDs: in.ChannelIDs, EscalationChannelIDs: in.EscalationChannelIDs, NotifyAssignee: in.NotifyAssignee,
		NotifyWatchers: in.NotifyWatchers, NotifyOwners: in.NotifyOwners, ThrottleSeconds: in.ThrottleSeconds,
		EscalateAfterSeconds: in.EscalateAfterSeconds, Enabled: !in.Disabled}
	if err := s.validate(ctx, &r); err != nil {
		return Rule{}, err
	}
	now := s.now()
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO alert_rules (project_id, name, trigger, trigger_config, filters, notify_assignee,
			notify_watchers, notify_owners, throttle_seconds, escalate_after_seconds, is_enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			r.ProjectID, r.Name, r.Trigger, mustJSON(r.Config), mustJSON(r.Filters), b2i(r.NotifyAssignee), b2i(r.NotifyWatchers),
			b2i(r.NotifyOwners), nullInt(r.ThrottleSeconds), nullInt(r.EscalateAfterSeconds), b2i(r.Enabled),
			now.UnixMilli(), now.UnixMilli()).Scan(&r.ID)
		if err != nil {
			if strings.Contains(err.Error(), "FOREIGN KEY") {
				return fmt.Errorf("%w: project %d does not exist", ErrInvalid, r.ProjectID)
			}
			return err
		}
		if err := writeChannels(ctx, tx, r); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, a, activity.Entry{Action: "alert_rule.create", TargetType: "alert_rule",
			TargetID: r.ID, ProjectID: r.ProjectID, Details: ruleDetails(r)})
	})
	if err != nil {
		return Rule{}, err
	}
	s.invalidate(r.ProjectID)
	return s.GetRule(ctx, r.ID)
}

// UpdateRule changes a rule. The trigger and project of a rule never change (make a new rule).
func (s *Service) UpdateRule(ctx context.Context, a activity.Actor, id int64, up RuleUpdate) (Rule, error) {
	if err := s.validActor(a); err != nil {
		return Rule{}, err
	}
	r, err := loadRule(ctx, s.db.Read(), id)
	if err != nil {
		return Rule{}, err
	}
	if up.Name != nil {
		r.Name = *up.Name
	}
	if up.Config != nil {
		r.Config = *up.Config
	}
	if up.Filters != nil {
		r.Filters = *up.Filters
	}
	if up.ChannelIDs != nil {
		r.ChannelIDs = *up.ChannelIDs
	}
	if up.EscalationChannelIDs != nil {
		r.EscalationChannelIDs = *up.EscalationChannelIDs
	}
	if up.NotifyAssignee != nil {
		r.NotifyAssignee = *up.NotifyAssignee
	}
	if up.NotifyWatchers != nil {
		r.NotifyWatchers = *up.NotifyWatchers
	}
	if up.NotifyOwners != nil {
		r.NotifyOwners = *up.NotifyOwners
	}
	if up.ClearThrottle {
		r.ThrottleSeconds = nil
	} else if up.ThrottleSeconds != nil {
		r.ThrottleSeconds = up.ThrottleSeconds
	}
	if up.ClearEscalation {
		r.EscalateAfterSeconds, r.EscalationChannelIDs = nil, nil
	} else if up.EscalateAfterSeconds != nil {
		r.EscalateAfterSeconds = up.EscalateAfterSeconds
	}
	if up.Enabled != nil {
		r.Enabled = *up.Enabled
	}
	if err := s.validate(ctx, &r); err != nil {
		return Rule{}, err
	}
	now := s.now()
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE alert_rules SET name = ?, trigger_config = ?, filters = ?, notify_assignee = ?,
			notify_watchers = ?, notify_owners = ?, throttle_seconds = ?, escalate_after_seconds = ?, is_enabled = ?, updated_at = ?
			WHERE id = ?`, r.Name, mustJSON(r.Config), mustJSON(r.Filters), b2i(r.NotifyAssignee), b2i(r.NotifyWatchers),
			b2i(r.NotifyOwners), nullInt(r.ThrottleSeconds), nullInt(r.EscalateAfterSeconds), b2i(r.Enabled), now.UnixMilli(), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: alert rule %d", ErrNotFound, id)
		}
		if err := writeChannels(ctx, tx, r); err != nil {
			return err
		}
		if r.EscalateAfterSeconds == nil || !r.Enabled {
			if _, err := tx.ExecContext(ctx, `UPDATE alert_state SET escalate_at = NULL WHERE rule_id = ? AND escalate_at IS NOT NULL`, id); err != nil {
				return err
			}
		}
		return activity.Record(ctx, tx, now, a, activity.Entry{Action: "alert_rule.update", TargetType: "alert_rule",
			TargetID: id, ProjectID: r.ProjectID, Details: ruleDetails(r)})
	})
	if err != nil {
		return Rule{}, err
	}
	s.invalidate(r.ProjectID)
	return s.GetRule(ctx, id)
}

// DeleteRule removes a rule and its state. Agents may not delete (D16).
func (s *Service) DeleteRule(ctx context.Context, a activity.Actor, id int64) error {
	if err := s.validActor(a); err != nil {
		return err
	}
	if a.IsAgent() {
		return ErrAgentForbidden
	}
	r, err := loadRule(ctx, s.db.Read(), id)
	if err != nil {
		return err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = ?`, id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, s.now(), a, activity.Entry{Action: "alert_rule.delete", TargetType: "alert_rule",
			TargetID: id, ProjectID: r.ProjectID, Details: map[string]any{"name": r.Name, "trigger": r.Trigger}})
	})
	if err == nil {
		s.invalidate(r.ProjectID)
	}
	return err
}

// TestRule sends a test message to each notify channel of the rule now (notifications.SendTest) and records
// alert_rule.test. People are not e-mailed by a test.
func (s *Service) TestRule(ctx context.Context, a activity.Actor, id int64) ([]notifications.Delivery, error) {
	if err := s.validActor(a); err != nil {
		return nil, err
	}
	r, err := loadRule(ctx, s.db.Read(), id)
	if err != nil {
		return nil, err
	}
	var out []notifications.Delivery
	for _, cid := range r.ChannelIDs {
		d, err := s.d.Notifier.SendTest(ctx, a, cid)
		if err != nil {
			return out, err
		}
		out = append(out, d)
	}
	statuses := make([]string, 0, len(out))
	for _, d := range out {
		statuses = append(statuses, d.Status)
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return activity.Record(ctx, tx, s.now(), a, activity.Entry{Action: "alert_rule.test", TargetType: "alert_rule",
			TargetID: id, ProjectID: r.ProjectID, Details: map[string]any{"name": r.Name, "statuses": statuses}})
	})
	return out, err
}

// ListDeliveries returns the delivery log of a rule, newest first (before: id cursor, 0 = newest).
func (s *Service) ListDeliveries(ctx context.Context, ruleID, before int64, limit int) ([]notifications.Delivery, error) {
	return s.d.Notifier.ListDeliveries(ctx, notifications.DeliveryFilter{RuleID: ruleID, Before: before, Limit: limit})
}

// ---- mutes ----

// Mute is an issue's alert mute.
type Mute struct {
	IssueID    int64
	MutedUntil *time.Time // nil = until unmuted
	CreatedAt  time.Time
}

// MuteIssue stops all alerts (and pending escalations) of an issue until until (nil = until unmuted).
func (s *Service) MuteIssue(ctx context.Context, a activity.Actor, issueID int64, until *time.Time) error {
	if err := s.validActor(a); err != nil {
		return err
	}
	now := s.now()
	if until != nil && !until.After(now) {
		return fmt.Errorf("%w: mute end must be in the future", ErrInvalid)
	}
	iss, err := s.d.Facts.Issue(ctx, issueID)
	if err != nil {
		return err
	}
	var u any
	details := map[string]any{"until": nil}
	if until != nil {
		u = until.UnixMilli()
		details["until"] = until.UTC().Format(time.RFC3339)
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO issue_alert_mutes (issue_id, muted_until, created_at) VALUES (?, ?, ?)
			ON CONFLICT (issue_id) DO UPDATE SET muted_until = excluded.muted_until, created_at = excluded.created_at`,
			issueID, u, now.UnixMilli()); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, a, activity.Entry{Action: "issue.alerts_mute", TargetType: "issue",
			TargetID: issueID, ProjectID: iss.ProjectID, Details: details})
	})
}

// UnmuteIssue lifts an issue's mute. Unmuting an issue that is not muted does nothing.
func (s *Service) UnmuteIssue(ctx context.Context, a activity.Actor, issueID int64) error {
	if err := s.validActor(a); err != nil {
		return err
	}
	iss, err := s.d.Facts.Issue(ctx, issueID)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM issue_alert_mutes WHERE issue_id = ?`, issueID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		return activity.Record(ctx, tx, s.now(), a, activity.Entry{Action: "issue.alerts_unmute", TargetType: "issue",
			TargetID: issueID, ProjectID: iss.ProjectID})
	})
}

// GetMute returns the issue's mute, or nil when its alerts are not muted (an expired mute counts as none).
func (s *Service) GetMute(ctx context.Context, issueID int64) (*Mute, error) {
	return getMute(ctx, s.db.Read(), issueID, s.now())
}

func getMute(ctx context.Context, q bun.IDB, issueID int64, now time.Time) (*Mute, error) {
	var until sql.NullInt64
	var created int64
	err := q.QueryRowContext(ctx, `SELECT muted_until, created_at FROM issue_alert_mutes WHERE issue_id = ?`, issueID).Scan(&until, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := &Mute{IssueID: issueID, CreatedAt: time.UnixMilli(created).UTC()}
	if until.Valid {
		if until.Int64 <= now.UnixMilli() {
			return nil, nil
		}
		t := time.UnixMilli(until.Int64).UTC()
		m.MutedUntil = &t
	}
	return m, nil
}

func upper(s string) string { return strings.ToUpper(s) }
func itoa(n int64) string   { return strconv.FormatInt(n, 10) }
