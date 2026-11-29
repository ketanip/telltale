package digestsql_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/modules/notifications/digestsql"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

type users []notifications.Recipient

func (u users) Recipient(_ context.Context, id int64) (notifications.Recipient, error) {
	for _, r := range u {
		if r.ID == id {
			return r, nil
		}
	}
	return notifications.Recipient{}, nil
}
func (u users) Recipients(context.Context) ([]notifications.Recipient, error) { return u, nil }

type tz struct{ loc *time.Location }

func (t tz) Timezone(context.Context) (*time.Location, error) { return t.loc, nil }

func setup(t *testing.T, now time.Time) (*db.DB, *notifications.Service, *clock.Fake) {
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
	clk := clock.NewFake(now)
	sealer, _ := notifications.NewAESSealer([]byte(strings.Repeat("d", 32)))
	ads, _ := notifications.OpenAll(notifications.Env{Clock: clk, Config: config.Notifications{TelegramAPIURL: "http://127.0.0.1:1",
		SMTP: config.SMTP{Host: "smtp.example.test", Port: 587, Security: config.SMTPStartTLS, From: "t@example.test", Timeout: time.Second}}})
	svc, err := notifications.New(notifications.Deps{DB: d, Clock: clk, Sealer: sealer, Adapters: ads, BaseURL: "https://errors.example.test",
		Users: users{{ID: 1, Name: "ada", Email: "ada@example.test", Active: true}, {ID: 2, Name: "bo", Email: "bo@example.test", Active: true},
			{ID: 3, Name: "cy", Email: "cy@example.test", Active: false}}})
	if err != nil {
		t.Fatal(err)
	}
	return d, svc, clk
}

func exec(t *testing.T, d *db.DB, q string, args ...any) {
	t.Helper()
	if err := d.Write(context.Background(), func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestWeeklyDigest(t *testing.T) {
	loc := time.FixedZone("IST", 5*3600+1800)
	sched := time.Date(2026, 11, 30, 9, 0, 0, 0, loc) // Monday 09:00 in the org timezone
	d, svc, clk := setup(t, sched.Add(-time.Minute))
	ctx := context.Background()
	in := func(dd time.Duration) int64 { return sched.Add(-dd).UnixMilli() }
	exec(t, d, `INSERT INTO projects (id, slug, name, created_at, updated_at) VALUES (1, 'web-shop', 'Web shop', 0, 0)`)
	exec(t, d, `INSERT INTO issues (id, project_id, short_id, type, title, level, platform, first_seen, last_seen, times_seen, assignee_user_id, updated_at)
		VALUES (1, 1, 1, 'error', 'Old but busy', 'error', 'python', ?, ?, 900, 1, 0),
		       (2, 1, 2, 'error', 'New this week', 'error', 'python', ?, ?, 5, NULL, 0),
		       (3, 1, 3, 'error', 'New last month', 'error', 'python', ?, ?, 1, 2, 0)`,
		in(30*24*time.Hour), in(time.Hour), in(48*time.Hour), in(47*time.Hour), in(40*24*time.Hour), in(40*24*time.Hour))
	exec(t, d, `INSERT INTO issue_hourly_counts (issue_id, bucket_start, times_seen) VALUES (1, ?, 400), (1, ?, 500), (2, ?, 5), (1, ?, 77)`,
		time.UnixMilli(in(2*time.Hour)).Truncate(time.Hour).UnixMilli(), time.UnixMilli(in(30*time.Hour)).Truncate(time.Hour).UnixMilli(),
		time.UnixMilli(in(47*time.Hour)).Truncate(time.Hour).UnixMilli(), time.UnixMilli(in(9*24*time.Hour)).Truncate(time.Hour).UnixMilli())
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return activity.Record(ctx, tx, sched.Add(-time.Hour), activity.SystemActor("ingest"), activity.Entry{Action: "issue.regress",
			TargetType: "issue", TargetID: 1, ProjectID: 1})
	}); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := svc.UpdatePreferences(ctx, activity.UserActor(2, "bo", activity.ViaUI), 2, notifications.PreferencesUpdate{WeeklyDigest: &off}); err != nil {
		t.Fatal(err)
	}
	opts := notifications.DigestOptions{Source: digestsql.New(d.Read(), "https://errors.example.test"), Timezone: tz{loc}, Weekday: time.Monday, Hour: 9}

	// One minute before the hour: last week's slot is more than 24h ago, nothing is sent.
	if n, err := svc.DigestTick(ctx, opts); err != nil || n != 0 {
		t.Fatalf("before = %d, %v", n, err)
	}
	clk.Advance(2 * time.Minute)
	n, err := svc.DigestTick(ctx, opts)
	if err != nil || n != 1 { // ada only: bo opted out, cy is deactivated
		t.Fatalf("sent = %d, %v", n, err)
	}
	if n, _ := svc.DigestTick(ctx, opts); n != 0 {
		t.Fatalf("sent twice: %d", n)
	}
	var msg string
	var user int64
	if err := d.Read().QueryRowContext(ctx, `SELECT user_id, message FROM notification_deliveries WHERE source = 'digest'`).Scan(&user, &msg); err != nil {
		t.Fatal(err)
	}
	var m notifications.Message
	_ = json.Unmarshal([]byte(msg), &m)
	g := m.Digest
	if user != 1 || g == nil || g.NewIssues != 1 || g.Regressions != 1 || g.Events != 905 || len(g.Top) != 2 ||
		g.Top[0].ShortID != "WEB-SHOP-1" || g.Top[0].Events != 900 || g.AssignedNum != 1 || g.New[0].Title != "New this week" ||
		g.Timezone != "IST" || !strings.HasPrefix(g.Top[0].URL, "https://errors.example.test/issues/1") {
		t.Fatalf("digest = %+v", g)
	}
	// Next week: nothing new, but issue 1 is still assigned to ada, so she gets one again.
	clk.Advance(7 * 24 * time.Hour)
	if n, _ := svc.DigestTick(ctx, opts); n != 1 {
		t.Fatalf("second week sent %d", n)
	}
}

var scanRE = regexp.MustCompile(`\bSCAN (\w+)`)

func TestQueryPlans(t *testing.T) {
	d, _, _ := setup(t, time.Now())
	plans := map[string]struct {
		q    string
		args []any
		want string
	}{
		"due":           {`SELECT id FROM notification_deliveries WHERE status = 'pending' AND next_attempt_at <= ? ORDER BY next_attempt_at LIMIT 100`, []any{0}, "notification_deliveries_due"},
		"by channel":    {`SELECT id FROM notification_deliveries WHERE channel_id = ? ORDER BY created_at DESC, id DESC LIMIT 50`, []any{1}, "notification_deliveries_channel"},
		"by rule":       {`SELECT id FROM notification_deliveries WHERE rule_id = ? ORDER BY created_at DESC, id DESC LIMIT 50`, []any{1}, "notification_deliveries_rule"},
		"all":           {`SELECT id FROM notification_deliveries ORDER BY created_at DESC, id DESC LIMIT 50`, nil, "notification_deliveries_created"},
		"prune":         {`SELECT id FROM notification_deliveries WHERE created_at < ? AND status <> 'pending' LIMIT 1000`, []any{0}, "notification_deliveries_created"},
		"prefs":         {`SELECT email_alerts FROM notification_preferences WHERE user_id = ?`, []any{1}, "INTEGER PRIMARY KEY"},
		"new issues":    {`SELECT count(*) FROM issues WHERE project_id = ? AND status IN ('unresolved', 'resolved', 'ignored') AND first_seen >= ? AND first_seen < ?`, []any{1, 0, 1}, "issues_project_status_first_seen"},
		"regressions":   {`SELECT DISTINCT target_id FROM activity_log WHERE action = 'issue.regress' AND created_at >= ? AND created_at < ? AND target_id IS NOT NULL`, []any{0, 1}, "activity_log_action"},
		"week buckets":  {`SELECT issue_id, sum(times_seen) AS n FROM issue_hourly_counts WHERE bucket_start >= ? AND bucket_start < ? GROUP BY issue_id`, []any{0, 1}, "issue_hourly_counts_bucket"},
		"assigned":      {`SELECT id FROM issues WHERE assignee_user_id = ? AND status = 'unresolved' ORDER BY last_seen DESC LIMIT 5`, []any{1}, "issues_assignee"},
		"channel by id": {`SELECT kind, is_enabled FROM notification_channels WHERE id = ?`, []any{1}, "INTEGER PRIMARY KEY"},
	}
	for name, p := range plans {
		rows, err := d.Read().QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+p.q, p.args...)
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
