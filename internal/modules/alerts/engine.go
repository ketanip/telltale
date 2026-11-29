package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// The engine. Signals arrive from the event bus (Subscribe, post-commit, never blocking the batch writer:
// the bus handler only enqueues), from the threshold sweep and from Handle. Run consumes them one at a time,
// so rule state is never raced, and once a minute sweeps frequency and user-count rules and due escalations.

// rulesFor returns the enabled rules of a project with the trigger, from the cache.
func (s *Service) rulesFor(ctx context.Context, projectID int64, trigger string) ([]Rule, error) {
	s.mu.RLock()
	rs, ok := s.cache[projectID]
	s.mu.RUnlock()
	if !ok {
		var err error
		rs, err = queryRules(ctx, s.db.Read(), `WHERE project_id = ? AND is_enabled = 1 ORDER BY id`, projectID)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.cache[projectID] = rs
		s.mu.Unlock()
	}
	var out []Rule
	for _, r := range rs {
		if r.Trigger == trigger {
			out = append(out, r)
		}
	}
	return out, nil
}

// Enqueue hands a signal to the engine without waiting. When the queue is full the signal is dropped and
// logged: alerting falls behind before ingest does.
func (s *Service) Enqueue(sig Signal) bool {
	select {
	case s.queue <- sig:
		return true
	default:
		s.log.Error("alerts: engine queue full, signal dropped", "trigger", sig.Trigger, "subject", sig.SubjectType, "id", sig.SubjectID)
		return false
	}
}

// Run evaluates queued signals and, every interval (0 = one minute), the threshold rules and due escalations.
// It returns when ctx is done.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case sig := <-s.queue:
			if err := s.Handle(ctx, sig); err != nil && ctx.Err() == nil {
				s.log.Error("alerts: evaluate", "trigger", sig.Trigger, "subject", sig.SubjectID, "err", err)
			}
		case <-t.C:
			if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("alerts: sweep", "err", err)
			}
		}
	}
}

// Sweep runs the threshold rules and due escalations once.
func (s *Service) Sweep(ctx context.Context) error {
	return errors.Join(s.SweepThresholds(ctx), s.SweepEscalations(ctx))
}

// Handle evaluates one signal now against the rules of its project and trigger.
func (s *Service) Handle(ctx context.Context, sig Signal) error {
	if sig.At.IsZero() {
		sig.At = s.now()
	}
	if sig.Resolves {
		if err := s.cancelEscalations(ctx, sig); err != nil {
			return err
		}
	}
	rules, err := s.rulesFor(ctx, sig.ProjectID, sig.Trigger)
	if err != nil || len(rules) == 0 {
		return err
	}
	var iss *Issue
	if sig.SubjectType == SubjectIssue {
		m, err := getMute(ctx, s.db.Read(), sig.SubjectID, s.now())
		if err != nil || m != nil {
			return err
		}
		i, err := s.d.Facts.Issue(ctx, sig.SubjectID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if i.Status != "unresolved" {
			return nil // resolved or ignored again before the signal was handled
		}
		iss = &i
	}
	var errs []error
	for _, r := range rules {
		ok, err := s.matches(ctx, r.Filters, sig, iss)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			errs = append(errs, s.fire(ctx, r, sig, iss))
		}
	}
	return errors.Join(errs...)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// matches applies the rule filters.
func (s *Service) matches(ctx context.Context, f Filters, sig Signal, iss *Issue) (bool, error) {
	if f.Empty() {
		return true, nil
	}
	if iss == nil {
		if len(f.Levels) > 0 && !contains(f.Levels, sig.Level) {
			return false, nil
		}
		if len(f.Environments) > 0 && !contains(f.Environments, sig.Environment) {
			return false, nil
		}
		if len(f.Releases) > 0 && !contains(f.Releases, sig.Release) {
			return false, nil
		}
		for k, v := range f.Tags {
			if sig.Tags[k] != v {
				return false, nil
			}
		}
		return true, nil
	}
	if len(f.Levels) > 0 && !contains(f.Levels, iss.Level) {
		return false, nil
	}
	check := func(key string, values []string) (bool, error) {
		if len(values) == 0 {
			return true, nil
		}
		return s.d.Facts.HasTag(ctx, iss.ID, key, values)
	}
	if ok, err := check("environment", f.Environments); !ok || err != nil {
		return false, err
	}
	if ok, err := check("release", f.Releases); !ok || err != nil {
		return false, err
	}
	for k, v := range f.Tags {
		if ok, err := check(k, []string{v}); !ok || err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *Service) throttle(ctx context.Context, r Rule) (time.Duration, error) {
	if r.ThrottleSeconds != nil {
		return time.Duration(*r.ThrottleSeconds) * time.Second, nil
	}
	if s.d.Org == nil {
		return DefaultThrottle, nil
	}
	return s.d.Org.AlertThrottle(ctx)
}

var triggerTitles = map[string]string{
	TriggerIssueCreated:   "New issue",
	TriggerIssueRegressed: "Regression",
	TriggerIssueUnsnoozed: "Issue is back",
	TriggerFrequency:      "Issue is frequent",
	TriggerUserCount:      "Issue affects many users",
}

// message builds the notification for a rule firing on sig.
func (s *Service) message(r Rule, sig Signal, iss *Issue, escalation bool) notifications.Message {
	m := notifications.Message{Event: r.Trigger, Title: sig.Title, Headline: sig.Headline, URL: sig.URL, Level: sig.Level,
		Fields: append([]notifications.Field(nil), sig.Fields...), At: sig.At,
		Data: map[string]any{"rule_id": r.ID, "rule": r.Name, "trigger": r.Trigger, "project_id": r.ProjectID,
			"subject_type": sig.SubjectType, "subject_id": sig.SubjectID}}
	for k, v := range sig.Data {
		m.Data[k] = v
	}
	if iss != nil {
		if m.Title == "" {
			t := triggerTitles[r.Trigger]
			if t == "" {
				t = "Alert"
			}
			m.Title = t + " in " + iss.ProjectSlug
		}
		if m.Headline == "" {
			m.Headline = iss.Title
		}
		if m.URL == "" {
			m.URL = strings.TrimRight(s.d.BaseURL, "/") + fmt.Sprintf(IssuePath, iss.ID)
		}
		m.Level, m.Project = iss.Level, iss.ProjectSlug
		if iss.Culprit != "" {
			m.Text = iss.Culprit
		}
		m.Fields = append([]notifications.Field{{Name: "Issue", Value: iss.ShortIDText()}, {Name: "Level", Value: iss.Level},
			{Name: "Events", Value: itoa(iss.TimesSeen)}, {Name: "Users", Value: itoa(iss.UserCount)}}, m.Fields...)
		m.Data["issue_id"], m.Data["short_id"] = iss.ID, iss.ShortIDText()
	}
	switch r.Trigger {
	case TriggerFrequency:
		m.Fields = append(m.Fields, notifications.Field{Name: "Threshold",
			Value: fmt.Sprintf("%d events in %s", r.Config.Threshold, time.Duration(r.Config.WindowSeconds)*time.Second)})
	case TriggerUserCount:
		m.Fields = append(m.Fields, notifications.Field{Name: "Threshold", Value: fmt.Sprintf("%d users", r.Config.Threshold)})
	}
	m.Fields = append(m.Fields, notifications.Field{Name: "Rule", Value: r.Name})
	if escalation {
		m.Event = "escalation"
		m.Title = "Still unresolved: " + m.Title
		m.Data["escalation"] = true
	}
	return m
}

// people returns the users a rule notifies for an issue.
func (s *Service) people(ctx context.Context, r Rule, iss *Issue) ([]int64, error) {
	if iss == nil {
		return nil, nil
	}
	var out []int64
	if r.NotifyAssignee && iss.AssigneeUserID > 0 {
		out = append(out, iss.AssigneeUserID)
	}
	if r.NotifyWatchers {
		w, err := s.d.Facts.Watchers(ctx, iss.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, w...)
	}
	if r.NotifyOwners {
		o, err := s.d.Facts.Owners(ctx, iss.ProjectID)
		if err != nil {
			return nil, err
		}
		out = append(out, o...)
	}
	return dedupe(out), nil
}

// fire applies throttling and, when the rule may fire, writes its state, queues the deliveries and records
// alert.fire, all in one transaction.
func (s *Service) fire(ctx context.Context, r Rule, sig Signal, iss *Issue) error {
	thr, err := s.throttle(ctx, r)
	if err != nil {
		return err
	}
	users, err := s.people(ctx, r, iss)
	if err != nil {
		return err
	}
	now := s.now()
	msg := s.message(r, sig, iss, false)
	fired := false
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var last int64
		var escAt sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT last_fired_at, escalate_at FROM alert_state WHERE rule_id = ? AND subject_type = ? AND subject_id = ?`,
			r.ID, sig.SubjectType, sig.SubjectID).Scan(&last, &escAt)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if exists && (r.Trigger == TriggerUserCount || now.UnixMilli()-last < thr.Milliseconds()) {
			_, err := tx.ExecContext(ctx, `UPDATE alert_state SET suppressed = suppressed + 1 WHERE rule_id = ? AND subject_type = ? AND subject_id = ?`,
				r.ID, sig.SubjectType, sig.SubjectID)
			return err
		}
		var esc any
		switch {
		case escAt.Valid:
			esc = escAt.Int64 // keep the pending escalation of the episode
		case r.EscalateAfterSeconds != nil && !sig.Resolves:
			esc = now.Add(time.Duration(*r.EscalateAfterSeconds) * time.Second).UnixMilli()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO alert_state (rule_id, subject_type, subject_id, last_fired_at, escalate_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT (rule_id, subject_type, subject_id) DO UPDATE SET last_fired_at = excluded.last_fired_at,
			fire_count = fire_count + 1, escalate_at = excluded.escalate_at,
			escalated_at = CASE WHEN excluded.escalate_at IS NULL THEN escalated_at ELSE NULL END`,
			r.ID, sig.SubjectType, sig.SubjectID, now.UnixMilli(), esc); err != nil {
			return err
		}
		ids, err := s.d.Notifier.NotifyTx(ctx, tx, notifications.Notification{ChannelIDs: r.ChannelIDs, UserIDs: users,
			Message: msg, Source: notifications.SourceAlert, RuleID: r.ID, SubjectType: sig.SubjectType, SubjectID: sig.SubjectID})
		if err != nil {
			return err
		}
		fired = true
		return activity.Record(ctx, tx, now, activity.SystemActor(ActorName), activity.Entry{Action: "alert.fire",
			TargetType: sig.SubjectType, TargetID: sig.SubjectID, ProjectID: r.ProjectID,
			Details: map[string]any{"rule_id": r.ID, "rule": r.Name, "trigger": r.Trigger, "deliveries": len(ids)}})
	})
	if err == nil && fired {
		s.d.Notifier.Wake()
	}
	return err
}

// SweepThresholds evaluates every enabled frequency and user-count rule.
func (s *Service) SweepThresholds(ctx context.Context) error {
	rules, err := queryRules(ctx, s.db.Read(), `WHERE is_enabled = 1 AND trigger IN (?, ?) ORDER BY id`, TriggerFrequency, TriggerUserCount)
	if err != nil {
		return err
	}
	now := s.now()
	var errs []error
	for _, r := range rules {
		var cands []IssueCount
		if r.Trigger == TriggerFrequency {
			since := now.Add(-time.Duration(r.Config.WindowSeconds) * time.Second).Truncate(time.Hour)
			cands, err = s.d.Facts.FrequentIssues(ctx, r.ProjectID, since, r.Config.Threshold)
		} else {
			cands, err = s.d.Facts.IssuesWithUsers(ctx, r.ProjectID, now.Add(-time.Hour), r.Config.Threshold)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, c := range cands {
			sig := Signal{Trigger: r.Trigger, ProjectID: r.ProjectID, SubjectType: SubjectIssue, SubjectID: c.IssueID, At: now,
				Data: map[string]any{"count": c.Count}}
			errs = append(errs, s.handleRule(ctx, r, sig))
		}
	}
	return errors.Join(errs...)
}

// handleRule evaluates a signal against one rule (the threshold sweep already knows the rule).
func (s *Service) handleRule(ctx context.Context, r Rule, sig Signal) error {
	m, err := getMute(ctx, s.db.Read(), sig.SubjectID, s.now())
	if err != nil || m != nil {
		return err
	}
	iss, err := s.d.Facts.Issue(ctx, sig.SubjectID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil || iss.Status != "unresolved" {
		return err
	}
	ok, err := s.matches(ctx, r.Filters, sig, &iss)
	if err != nil || !ok {
		return err
	}
	return s.fire(ctx, r, sig, &iss)
}

// SweepEscalations sends due escalations: once per firing episode, to the rule's escalation channels, when
// the issue is still unresolved and not muted. Otherwise the pending escalation is dropped.
func (s *Service) SweepEscalations(ctx context.Context) error {
	now := s.now()
	type due struct {
		rule  int64
		stype string
		sid   int64
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT rule_id, subject_type, subject_id FROM alert_state
		WHERE escalate_at IS NOT NULL AND escalate_at <= ? ORDER BY escalate_at LIMIT 200`, now.UnixMilli())
	if err != nil {
		return err
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.rule, &d.stype, &d.sid); err != nil {
			rows.Close()
			return err
		}
		list = append(list, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, d := range list {
		errs = append(errs, s.escalate(ctx, d.rule, d.stype, d.sid))
	}
	return errors.Join(errs...)
}

func (s *Service) escalate(ctx context.Context, ruleID int64, stype string, sid int64) error {
	now := s.now()
	clear := func() error {
		return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE alert_state SET escalate_at = NULL WHERE rule_id = ? AND subject_type = ? AND subject_id = ?`,
				ruleID, stype, sid)
			return err
		})
	}
	r, err := loadRule(ctx, s.db.Read(), ruleID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !r.Enabled || len(r.EscalationChannelIDs) == 0 {
		return clear()
	}
	sig := Signal{Trigger: r.Trigger, ProjectID: r.ProjectID, SubjectType: stype, SubjectID: sid, At: now}
	var iss *Issue
	if stype == SubjectIssue {
		m, err := getMute(ctx, s.db.Read(), sid, now)
		if err != nil {
			return err
		}
		i, err := s.d.Facts.Issue(ctx, sid)
		if errors.Is(err, ErrNotFound) || (err == nil && (i.Status != "unresolved" || m != nil)) {
			return clear()
		}
		if err != nil {
			return err
		}
		iss = &i
	} else {
		sig.Title = "Monitor alert"
	}
	msg := s.message(r, sig, iss, true)
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE alert_state SET escalate_at = NULL, escalated_at = ? WHERE rule_id = ? AND subject_type = ?
			AND subject_id = ? AND escalate_at IS NOT NULL`, now.UnixMilli(), ruleID, stype, sid)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // cancelled meanwhile
		}
		ids, err := s.d.Notifier.NotifyTx(ctx, tx, notifications.Notification{ChannelIDs: r.EscalationChannelIDs, Message: msg,
			Source: notifications.SourceEscalation, RuleID: r.ID, SubjectType: stype, SubjectID: sid})
		if err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, activity.SystemActor(ActorName), activity.Entry{Action: "alert.escalate",
			TargetType: stype, TargetID: sid, ProjectID: r.ProjectID,
			Details: map[string]any{"rule_id": r.ID, "rule": r.Name, "deliveries": len(ids)}})
	})
	if err == nil {
		s.d.Notifier.Wake()
	}
	return err
}

// cancelEscalations drops the pending escalations of a recovered subject (rules of its project only). One
// primary-key update per rule of the project: alert_state has no index on the subject alone.
func (s *Service) cancelEscalations(ctx context.Context, sig Signal) error {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id FROM alert_rules WHERE project_id = ?`, sig.ProjectID)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE alert_state SET escalate_at = NULL WHERE rule_id = ? AND subject_type = ?
				AND subject_id = ? AND escalate_at IS NOT NULL`, id, sig.SubjectType, sig.SubjectID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Drain handles every signal already queued, now, and returns how many (shutdown and tests).
func (s *Service) Drain(ctx context.Context) int {
	n := 0
	for {
		select {
		case sig := <-s.queue:
			n++
			if err := s.Handle(ctx, sig); err != nil && ctx.Err() == nil {
				s.log.Error("alerts: evaluate", "trigger", sig.Trigger, "subject", sig.SubjectID, "err", err)
			}
		default:
			return n
		}
	}
}
