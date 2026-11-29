package alerts_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/alerts"
	"github.com/ketanip/telltale/internal/modules/alerts/issuesql"
	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

var t0 = time.Date(2026, 11, 30, 10, 30, 0, 0, time.UTC)

var admin = activity.UserActor(1, "ada", activity.ViaUI)

type users struct{}

func (users) Recipient(_ context.Context, id int64) (notifications.Recipient, error) {
	return notifications.Recipient{ID: id, Name: fmt.Sprint("user", id), Email: fmt.Sprintf("user%d@example.test", id), Active: true}, nil
}
func (users) Recipients(context.Context) ([]notifications.Recipient, error) { return nil, nil }

type hookServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
}

func (h *hookServer) count() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.bodies) }

type env struct {
	t      *testing.T
	db     *db.DB
	clock  *clock.Fake
	notif  *notifications.Service
	svc    *alerts.Service
	hook   *hookServer
	chA    int64 // notify channel
	chB    int64 // escalation channel
	issue  int64 // unresolved issue in project 1, assignee 7, env production, release 1.0.0
	issue2 int64 // unresolved issue in project 1, env staging
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: d, clock: clock.NewFake(t0)}
	e.hook = &hookServer{}
	e.hook.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.hook.mu.Lock()
		e.hook.bodies = append(e.hook.bodies, string(b))
		e.hook.mu.Unlock()
	}))
	t.Cleanup(e.hook.Close)
	sealer, _ := notifications.NewAESSealer([]byte(strings.Repeat("m", 32)))
	ads, err := notifications.OpenAll(notifications.Env{HTTP: notifications.NewHTTPClient(true, 5*time.Second), Clock: e.clock,
		Config: config.Notifications{TelegramAPIURL: "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	e.notif, err = notifications.New(notifications.Deps{DB: d, Clock: e.clock, Sealer: sealer, Adapters: ads, Users: users{},
		BaseURL: "https://errors.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	e.svc, err = alerts.New(alerts.Deps{DB: d, Clock: e.clock, Facts: issuesql.New(d.Read()), Notifier: e.notif,
		Org:     alerts.ThrottleFunc(func(context.Context) (time.Duration, error) { return 10 * time.Minute, nil }),
		BaseURL: "https://errors.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"Hook A", "Hook B"} {
		ch, err := e.notif.CreateChannel(ctx, admin, notifications.NewChannel{Kind: notifications.KindWebhook, Name: name,
			Settings: map[string]string{"url": e.hook.URL + "/" + fmt.Sprint(i), "signing_secret": "made-up-signing-secret"}})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			e.chA = ch.ID
		} else {
			e.chB = ch.ID
		}
	}
	now := t0.UnixMilli()
	e.exec(`INSERT INTO projects (id, slug, name, created_at, updated_at) VALUES (1, 'web-shop', 'Web shop', ?, ?), (2, 'api', 'API', ?, ?)`, now, now, now, now)
	e.issue = e.addIssue(1, "TypeError: x is undefined", "error", 7, map[string]string{"environment": "production", "release": "1.0.0", "browser.name": "Firefox"})
	e.issue2 = e.addIssue(1, "Warning: slow query", "warning", 0, map[string]string{"environment": "staging"})
	e.exec(`INSERT INTO issue_watchers (issue_id, user_id, created_at) VALUES (?, 8, ?), (?, 7, ?)`, e.issue, now, e.issue, now)
	e.exec(`INSERT INTO ownership_rules (project_id, kind, pattern, assignee_user_id, created_at, updated_at) VALUES (1, 'path', 'src/*', 9, ?, ?)`, now, now)
	return e
}

var shortID int64

func (e *env) addIssue(project int64, title, level string, assignee int64, tags map[string]string) int64 {
	e.t.Helper()
	shortID++
	now := t0.UnixMilli()
	var a any
	if assignee > 0 {
		a = assignee
	}
	var id int64
	err := e.db.Write(context.Background(), func(ctx context.Context, tx bun.Tx) error {
		if err := tx.QueryRowContext(ctx, `INSERT INTO issues (project_id, short_id, type, title, level, platform, first_seen, last_seen,
			times_seen, user_count, assignee_user_id, updated_at) VALUES (?, ?, 'error', ?, ?, 'python', ?, ?, 1, 1, ?, ?) RETURNING id`,
			project, shortID, title, level, now, now, a, now).Scan(&id); err != nil {
			return err
		}
		for k, v := range tags {
			if _, err := tx.ExecContext(ctx, `INSERT INTO issue_tag_values (issue_id, key, value, project_id, times_seen, first_seen, last_seen)
				VALUES (?, ?, ?, ?, 1, ?, ?)`, id, k, v, project, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.db.Write(context.Background(), func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

func (e *env) int(q string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.db.Read().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (e *env) deliveries(source string) int64 {
	return e.int(`SELECT count(*) FROM notification_deliveries WHERE source = ?`, source)
}

func (e *env) rule(in alerts.RuleInput) alerts.Rule {
	e.t.Helper()
	if in.ProjectID == 0 {
		in.ProjectID = 1
	}
	if in.Name == "" {
		in.Name = "rule " + in.Trigger
	}
	if in.ChannelIDs == nil && !in.NotifyAssignee {
		in.ChannelIDs = []int64{e.chA}
	}
	r, err := e.svc.CreateRule(context.Background(), admin, in)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func created(issue int64) alerts.Signal {
	return alerts.Signal{Trigger: alerts.TriggerIssueCreated, ProjectID: 1, SubjectType: alerts.SubjectIssue, SubjectID: issue}
}

func TestRuleCRUDAndValidation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	esc := 600
	r := e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueRegressed, NotifyAssignee: true, ChannelIDs: []int64{e.chA, e.chA},
		EscalateAfterSeconds: &esc, EscalationChannelIDs: []int64{e.chB},
		Filters: alerts.Filters{Environments: []string{"production"}, Levels: []string{"ERROR"}}})
	if len(r.ChannelIDs) != 1 || r.EscalationChannelIDs[0] != e.chB || r.Filters.Levels[0] != "error" || !r.Enabled {
		t.Fatalf("rule = %+v", r)
	}
	bad := []alerts.RuleInput{
		{ProjectID: 1, Name: "x", Trigger: "nope", ChannelIDs: []int64{e.chA}},
		{ProjectID: 1, Name: "x", Trigger: alerts.TriggerFrequency, ChannelIDs: []int64{e.chA}, Config: alerts.TriggerConfig{Threshold: 5, WindowSeconds: 60}},
		{ProjectID: 1, Name: "x", Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{e.chA}, Config: alerts.TriggerConfig{Threshold: 5}},
		{ProjectID: 1, Name: "x", Trigger: alerts.TriggerIssueCreated},
		{ProjectID: 1, Name: "x", Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{999}},
		{ProjectID: 1, Name: "x", Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{e.chA}, EscalateAfterSeconds: &esc},
		{ProjectID: 1, Name: "x", Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{e.chA}, Filters: alerts.Filters{Levels: []string{"loud"}}},
		{ProjectID: 99, Name: "x", Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{e.chA}},
	}
	for i, in := range bad {
		if _, err := e.svc.CreateRule(ctx, admin, in); !errors.Is(err, alerts.ErrInvalid) {
			t.Errorf("bad[%d]: %v", i, err)
		}
	}
	name, off := "renamed", false
	r, err := e.svc.UpdateRule(ctx, admin, r.ID, alerts.RuleUpdate{Name: &name, Enabled: &off, ClearEscalation: true})
	if err != nil || r.Name != "renamed" || r.Enabled || r.EscalateAfterSeconds != nil || len(r.EscalationChannelIDs) != 0 {
		t.Fatalf("update = %+v, %v", r, err)
	}
	list, _ := e.svc.ListRules(ctx, 1)
	if len(list) != 1 {
		t.Fatalf("list = %d", len(list))
	}
	if err := e.svc.DeleteRule(ctx, activity.AgentActor(3, "bot", activity.ViaMCP, activity.TrustFull), r.ID); !errors.Is(err, alerts.ErrAgentForbidden) {
		t.Fatalf("agent delete: %v", err)
	}
	// Deleting a channel removes it from the rule (FK cascade).
	r2 := e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{e.chA, e.chB}})
	if err := e.notif.DeleteChannel(ctx, admin, e.chB); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.GetRule(ctx, r2.ID); len(got.ChannelIDs) != 1 {
		t.Fatalf("after channel delete = %+v", got.ChannelIDs)
	}
	if err := e.svc.DeleteRule(ctx, admin, r.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.int(`SELECT count(*) FROM activity_log WHERE action LIKE 'alert_rule.%' AND actor_type = 'user' AND project_id = 1`); n != 4 {
		t.Fatalf("activity = %d", n)
	}
}

func TestEventBusToDelivery(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueCreated, NotifyAssignee: true, NotifyWatchers: true, NotifyOwners: true,
		ChannelIDs: []int64{e.chA}})
	bus := eventbus.NewMemory(nil, 0)
	cancel := e.svc.Subscribe(bus)
	defer cancel()
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { e.svc.Run(runCtx, time.Hour); close(done) }()
	if err := bus.Publish(ctx, errortracker.IssueCreated{IssueID: e.issue, ProjectID: 1, Title: "TypeError", Release: "1.0.0", FirstSeen: t0}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.deliveries("alert") < 4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	<-done
	// Channel A + users 7 (assignee and watcher), 8 (watcher), 9 (owner).
	if n := e.deliveries("alert"); n != 4 {
		t.Fatalf("deliveries = %d", n)
	}
	if n := e.int(`SELECT count(*) FROM notification_deliveries WHERE user_id IN (7, 8, 9)`); n != 3 {
		t.Fatalf("people = %d", n)
	}
	if n := e.int(`SELECT count(*) FROM activity_log WHERE action = 'alert.fire' AND actor_type = 'system' AND target_id = ?`, e.issue); n != 1 {
		t.Fatalf("activity = %d", n)
	}
	if _, err := e.notif.ProcessDue(ctx); err != nil {
		t.Fatal(err)
	}
	if e.hook.count() != 1 || !strings.Contains(e.hook.bodies[0], `"short_id":"WEB-SHOP-`) || !strings.Contains(e.hook.bodies[0], "/issues/") {
		t.Fatalf("webhook bodies = %v", e.hook.bodies)
	}
}

func TestThrottle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	thr := 300
	r := e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueRegressed, ThrottleSeconds: &thr})
	reg := alerts.Signal{Trigger: alerts.TriggerIssueRegressed, ProjectID: 1, SubjectType: alerts.SubjectIssue, SubjectID: e.issue}
	for i := 0; i < 3; i++ {
		if err := e.svc.Handle(ctx, reg); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.deliveries("alert"); n != 1 {
		t.Fatalf("deliveries = %d", n)
	}
	if n := e.int(`SELECT suppressed FROM alert_state WHERE rule_id = ?`, r.ID); n != 2 {
		t.Fatalf("suppressed = %d", n)
	}
	e.clock.Advance(301 * time.Second)
	_ = e.svc.Handle(ctx, reg)
	if n := e.deliveries("alert"); n != 2 {
		t.Fatalf("after throttle = %d", n)
	}
	// Org default (10 minutes) applies without a rule value.
	r2 := e.rule(alerts.RuleInput{Name: "default throttle", Trigger: alerts.TriggerIssueRegressed, ChannelIDs: []int64{e.chB}})
	_ = r2
	_ = e.svc.Handle(ctx, reg) // r throttled, r2 fires
	e.clock.Advance(6 * time.Minute)
	_ = e.svc.Handle(ctx, reg) // r fires (>5m), r2 throttled (<10m)
	if n := e.int(`SELECT count(*) FROM notification_deliveries WHERE channel_id = ?`, e.chB); n != 1 {
		t.Fatalf("org default throttle: %d", n)
	}
}

func TestFiltersAndMute(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueCreated, Filters: alerts.Filters{Environments: []string{"production"},
		Levels: []string{"error", "fatal"}, Tags: map[string]string{"browser.name": "Firefox"}, Releases: []string{"1.0.0", "1.1.0"}}})
	_ = e.svc.Handle(ctx, created(e.issue2)) // staging + warning: no
	if n := e.deliveries("alert"); n != 0 {
		t.Fatalf("filtered out issue fired: %d", n)
	}
	until := t0.Add(time.Hour)
	if err := e.svc.MuteIssue(ctx, admin, e.issue, &until); err != nil {
		t.Fatal(err)
	}
	if m, _ := e.svc.GetMute(ctx, e.issue); m == nil || !m.MutedUntil.Equal(until) {
		t.Fatalf("mute = %+v", m)
	}
	_ = e.svc.Handle(ctx, created(e.issue))
	if n := e.deliveries("alert"); n != 0 {
		t.Fatalf("muted issue fired: %d", n)
	}
	if err := e.svc.UnmuteIssue(ctx, admin, e.issue); err != nil {
		t.Fatal(err)
	}
	_ = e.svc.Handle(ctx, created(e.issue))
	if n := e.deliveries("alert"); n != 1 {
		t.Fatalf("matching issue: %d", n)
	}
	// An expired mute no longer applies.
	past := t0.Add(time.Minute)
	_ = e.svc.MuteIssue(ctx, admin, e.issue2, &past)
	e.clock.Advance(2 * time.Minute)
	if m, _ := e.svc.GetMute(ctx, e.issue2); m != nil {
		t.Fatal("expired mute still active")
	}
	if n := e.int(`SELECT count(*) FROM activity_log WHERE action IN ('issue.alerts_mute', 'issue.alerts_unmute')`); n != 3 {
		t.Fatalf("mute activity = %d", n)
	}
	// Resolved issues do not alert.
	e.exec(`UPDATE issues SET status = 'resolved', resolution = 'now', resolved_at = ? WHERE id = ?`, t0.UnixMilli(), e.issue)
	e.clock.Advance(time.Hour)
	_ = e.svc.Handle(ctx, created(e.issue))
	if n := e.deliveries("alert"); n != 1 {
		t.Fatalf("resolved issue fired: %d", n)
	}
}

func TestFrequencyAndUserCountSweep(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	freq := e.rule(alerts.RuleInput{Trigger: alerts.TriggerFrequency, Config: alerts.TriggerConfig{Threshold: 100, WindowSeconds: 3600}})
	users := e.rule(alerts.RuleInput{Trigger: alerts.TriggerUserCount, Config: alerts.TriggerConfig{Threshold: 50}, ChannelIDs: []int64{e.chB}})
	hour := t0.Truncate(time.Hour).UnixMilli()
	e.exec(`INSERT INTO issue_hourly_counts (issue_id, bucket_start, times_seen) VALUES (?, ?, 60), (?, ?, 50), (?, ?, 500), (?, ?, 99)`,
		e.issue, hour, e.issue, hour-3600_000, e.issue, hour-10*3600_000, e.issue2, hour)
	// Window 1h → buckets from (now−1h) truncated to the hour: hour−1h and hour: 110 ≥ 100 for issue; issue2 has 99.
	if err := e.svc.SweepThresholds(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.int(`SELECT count(*) FROM alert_state WHERE rule_id = ?`, freq.ID); n != 1 {
		t.Fatalf("frequency fired for %d issues", n)
	}
	if n := e.int(`SELECT count(*) FROM alert_state WHERE rule_id = ? AND subject_id = ?`, freq.ID, e.issue); n != 1 {
		t.Fatal("wrong issue")
	}
	e.exec(`UPDATE issues SET user_count = 60, last_seen = ? WHERE id = ?`, t0.UnixMilli(), e.issue2)
	for i := 0; i < 3; i++ {
		_ = e.svc.SweepThresholds(ctx)
		e.clock.Advance(20 * time.Minute)
	}
	if n := e.int(`SELECT count(*) FROM notification_deliveries WHERE rule_id = ?`, users.ID); n != 1 {
		t.Fatalf("user_count fired %d times (once per issue)", n)
	}
}

func TestEscalation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	esc := 600
	r := e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueCreated, EscalateAfterSeconds: &esc, EscalationChannelIDs: []int64{e.chB}})
	_ = e.svc.Handle(ctx, created(e.issue))
	_ = e.svc.Handle(ctx, created(e.issue2))
	e.clock.Advance(5 * time.Minute)
	_ = e.svc.SweepEscalations(ctx)
	if n := e.deliveries("escalation"); n != 0 {
		t.Fatalf("early escalation: %d", n)
	}
	// issue2 gets resolved meanwhile: its escalation is dropped.
	e.exec(`UPDATE issues SET status = 'resolved', resolution = 'now', resolved_at = ? WHERE id = ?`, t0.UnixMilli(), e.issue2)
	e.clock.Advance(6 * time.Minute)
	if err := e.svc.SweepEscalations(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.int(`SELECT count(*) FROM notification_deliveries WHERE source = 'escalation' AND channel_id = ? AND subject_id = ?`, e.chB, e.issue); n != 1 {
		t.Fatalf("escalations = %d", n)
	}
	if n := e.deliveries("escalation"); n != 1 {
		t.Fatalf("total escalations = %d", n)
	}
	_ = e.svc.SweepEscalations(ctx)
	if n := e.deliveries("escalation"); n != 1 {
		t.Fatal("escalated twice")
	}
	if n := e.int(`SELECT count(*) FROM alert_state WHERE rule_id = ? AND escalate_at IS NOT NULL`, r.ID); n != 0 {
		t.Fatalf("pending = %d", n)
	}
	if n := e.int(`SELECT count(*) FROM activity_log WHERE action = 'alert.escalate'`); n != 1 {
		t.Fatalf("activity = %d", n)
	}
	// The message is marked as an escalation.
	var msg string
	_ = e.db.Read().QueryRowContext(ctx, `SELECT message FROM notification_deliveries WHERE source = 'escalation'`).Scan(&msg)
	if !strings.Contains(msg, `"event":"escalation"`) || !strings.Contains(msg, "Still unresolved") {
		t.Fatalf("message = %s", msg)
	}
}

// monitorMissed stands in for the Phase 9 event (alerts never imports monitors).
type monitorMissed struct {
	ProjectID, MonitorID int64
	Name, Environment    string
	Recovered            bool
}

func (m monitorMissed) EventName() string {
	if m.Recovered {
		return "monitors.monitor_recovered"
	}
	return "monitors.monitor_missed"
}

func TestMonitorPlugIn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	toSignal := func(ev eventbus.Event) (alerts.Signal, bool) {
		m, ok := ev.(monitorMissed)
		if !ok {
			return alerts.Signal{}, false
		}
		trig := alerts.TriggerMonitorMissed
		if m.Recovered {
			trig = alerts.TriggerMonitorRecovered
		}
		return alerts.Signal{Trigger: trig, ProjectID: m.ProjectID, SubjectType: alerts.SubjectMonitor, SubjectID: m.MonitorID,
			Title: "Missed check-in", Headline: m.Name, Level: "error", Environment: m.Environment, Resolves: m.Recovered}, true
	}
	e.svc.RegisterSource("monitors.monitor_missed", toSignal)
	e.svc.RegisterSource("monitors.monitor_recovered", toSignal)
	esc := 600
	e.rule(alerts.RuleInput{Trigger: alerts.TriggerMonitorMissed, Filters: alerts.Filters{Environments: []string{"production"}},
		EscalateAfterSeconds: &esc, EscalationChannelIDs: []int64{e.chB}})
	bus := eventbus.NewMemory(nil, 0)
	cancel := e.svc.Subscribe(bus)
	_ = bus.Publish(ctx, monitorMissed{ProjectID: 1, MonitorID: 5, Name: "nightly-backup", Environment: "staging"})
	_ = bus.Publish(ctx, monitorMissed{ProjectID: 1, MonitorID: 5, Name: "nightly-backup", Environment: "production"})
	_ = bus.Publish(ctx, monitorMissed{ProjectID: 1, MonitorID: 5, Recovered: true})
	cancel() // delivers what the subscription holds
	if q := e.svc.Drain(ctx); q != 3 {
		t.Fatalf("drained %d signals", q)
	}
	if n := e.int(`SELECT count(*) FROM notification_deliveries WHERE subject_type = 'monitor' AND source = 'alert'`); n != 1 {
		t.Fatalf("monitor deliveries = %d", n)
	}
	// The recovery cancelled the pending escalation.
	e.clock.Advance(time.Hour)
	_ = e.svc.SweepEscalations(ctx)
	if n := e.deliveries("escalation"); n != 0 {
		t.Fatalf("escalated after recovery: %d", n)
	}
}

func TestTestRuleAndDeliveries(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	r := e.rule(alerts.RuleInput{Trigger: alerts.TriggerIssueCreated, ChannelIDs: []int64{e.chA, e.chB}})
	ds, err := e.svc.TestRule(ctx, admin, r.ID)
	if err != nil || len(ds) != 2 || ds[0].Status != notifications.StatusDelivered {
		t.Fatalf("test = %+v, %v", ds, err)
	}
	_ = e.svc.Handle(ctx, created(e.issue))
	list, err := e.svc.ListDeliveries(ctx, r.ID, 0, 10)
	if err != nil || len(list) != 2 || list[0].RuleID != r.ID {
		t.Fatalf("deliveries = %+v, %v", list, err)
	}
}

var scanRE = regexp.MustCompile(`\bSCAN (\w+)`)

func TestQueryPlans(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plans := map[string]struct {
		q    string
		args []any
		want string
	}{
		"rules of project": {`SELECT id FROM alert_rules WHERE project_id = ? AND is_enabled = 1 ORDER BY id`, []any{1}, "alert_rules_project_trigger"},
		"frequency": {`SELECT i.id, sum(h.times_seen) AS n FROM issues i JOIN issue_hourly_counts h ON h.issue_id = i.id AND h.bucket_start >= ?
			WHERE i.project_id = ? AND i.status = 'unresolved' AND i.last_seen >= ? GROUP BY i.id HAVING n >= ?`, []any{0, 1, 0, 1}, "issues_project_status_last_seen"},
		"user count": {`SELECT id, user_count FROM issues WHERE project_id = ? AND status = 'unresolved' AND last_seen >= ? AND user_count >= ?`,
			[]any{1, 0, 1}, "issues_project_status_last_seen"},
		"escalations due": {`SELECT rule_id, subject_type, subject_id FROM alert_state WHERE escalate_at IS NOT NULL AND escalate_at <= ? ORDER BY escalate_at LIMIT 200`,
			[]any{0}, "alert_state_escalate"},
		"state":         {`SELECT last_fired_at, escalate_at FROM alert_state WHERE rule_id = ? AND subject_type = ? AND subject_id = ?`, []any{1, "issue", 1}, "PRIMARY KEY"},
		"has tag":       {`SELECT 1 FROM issue_tag_values WHERE issue_id = ? AND key = ? AND value IN (?, ?) LIMIT 1`, []any{1, "environment", "a", "b"}, "PRIMARY KEY"},
		"rule channels": {`SELECT purpose, channel_id FROM alert_rule_channels WHERE rule_id = ? ORDER BY purpose, channel_id`, []any{1}, "PRIMARY KEY"},
		"owners":        {`SELECT DISTINCT assignee_user_id FROM ownership_rules WHERE project_id = ?`, []any{1}, "ownership_rules_project"},
	}
	for name, p := range plans {
		rows, err := e.db.Read().QueryContext(ctx, "EXPLAIN QUERY PLAN "+p.q, p.args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			_ = rows.Scan(&id, &parent, &notused, &detail)
			plan = append(plan, detail)
		}
		rows.Close()
		all := strings.Join(plan, " | ")
		if !strings.Contains(all, p.want) {
			t.Errorf("%s: plan %q does not use %s", name, all, p.want)
		}
		if m := scanRE.FindStringSubmatch(all); m != nil && !strings.Contains(all, "USING") {
			t.Errorf("%s: full scan in %q", name, all)
		}
		t.Logf("%s: %s", name, all)
	}
}
