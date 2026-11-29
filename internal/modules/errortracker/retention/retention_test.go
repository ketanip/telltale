package retention_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/uptrace/bun"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/retention"
	"github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var t0 = time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)

var alice = activity.UserActor(1, "alice", activity.ViaCLI)

type env struct {
	t     *testing.T
	d     *db.DB
	clk   *clock.Fake
	store *sqlitestore.Store
	n     int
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
	now := t0.UnixMilli()
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for _, slug := range []string{"web-shop", "api"} {
			if _, err := tx.Tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, slug, slug, now, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(t0)
	return &env{t: t, d: d, clk: clk, store: sqlitestore.New(d, et.StoreConfig{Clock: clk, Logger: slog.New(slog.DiscardHandler)})}
}

type evOpt struct {
	project int64
	fn      string
	userID  string
	email   string
	at      time.Time
}

func (e *env) ingest(o evOpt) {
	e.t.Helper()
	e.n++
	if o.project == 0 {
		o.project = 1
	}
	if o.fn == "" {
		o.fn = "add_item"
	}
	if o.at.IsZero() {
		o.at = t0
	}
	id := fmt.Sprintf("%032x", e.n)
	payload, _ := json.Marshal(map[string]any{"event_id": id, "level": "error", "platform": "python", "message": "boom " + o.fn,
		"user": map[string]any{"id": o.userID, "email": o.email}})
	item := &ingest.EventItem{
		UnitMeta: ingest.UnitMeta{ProjectID: o.project, KeyID: 1, Received: o.at},
		Record: ingest.EventRecord{EventID: id, Timestamp: o.at, Received: o.at, Level: "error", Platform: "python", Handled: true,
			UserID: o.userID, UserEmail: o.email, Tags: map[string]string{"k": "v"},
			Exception: &ingest.ExceptionInfo{Type: "KeyError", Value: "x"},
			Frame:     &ingest.FrameInfo{Filename: "shop/cart.py", Module: "shop.cart", Function: o.fn}},
		Payload: payload,
	}
	p, err := et.Prepare(item)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.store.WriteEvents(context.Background(), []*et.PreparedEvent{p}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) int(q string, args ...any) int64 {
	e.t.Helper()
	var v int64
	if err := e.d.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return v
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.d.Write(context.Background(), func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.Tx.ExecContext(ctx, q, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func day(n int) time.Time { return t0.AddDate(0, 0, -n) }

func TestRetentionDeletesOldEventsInChunksAndKeepsCounters(t *testing.T) {
	e := newEnv(t)
	// Project 1 (org default 90 days): 7 old events, 2 recent, in one issue; a second issue only old.
	for i := 0; i < 7; i++ {
		e.ingest(evOpt{userID: fmt.Sprint("u", i), at: day(100 + i)})
	}
	e.ingest(evOpt{userID: "recent1", at: day(5)})
	e.ingest(evOpt{userID: "recent2", at: day(1)})
	e.ingest(evOpt{fn: "only_old", at: day(200)})
	// Project 2 keeps 10 days: events 20 and 3 days old.
	e.exec(`UPDATE projects SET retention_days = 10 WHERE id = 2`)
	e.ingest(evOpt{project: 2, at: day(20)})
	e.ingest(evOpt{project: 2, at: day(3), fn: "p2b"})

	before := e.int(`SELECT sum(times_seen) FROM issues`)
	users := e.int(`SELECT sum(user_count) FROM issues`)
	e.exec(`INSERT INTO issue_hourly_counts (issue_id, bucket_start, times_seen) VALUES (1, ?, 1)`, (day(120).UnixMilli()/3600000)*3600000)

	job := retention.New(e.d, e.clk, retention.Options{ChunkSize: 3, Logger: slog.New(slog.DiscardHandler)})
	res, err := job.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.EventsDeleted != 7+1+1 || res.PerProject[1] != 8 || res.PerProject[2] != 1 {
		t.Fatalf("result %+v", res)
	}
	if got := e.int(`SELECT count(*) FROM events`); got != 3 {
		t.Fatalf("events left %d", got)
	}
	if got := e.int(`SELECT count(*) FROM events WHERE occurred_at < ? AND project_id = 1`, day(90).UnixMilli()); got != 0 {
		t.Fatal("old events remain")
	}
	// Counters, affected users and aggregates stay.
	if got := e.int(`SELECT sum(times_seen) FROM issues`); got != before {
		t.Fatalf("times_seen %d want %d", got, before)
	}
	if got := e.int(`SELECT sum(user_count) FROM issues`); got != users {
		t.Fatalf("user_count %d want %d", got, users)
	}
	if e.int(`SELECT count(*) FROM issue_users`) != users {
		t.Fatal("issue_users changed")
	}
	if e.int(`SELECT count(*) FROM issues`) != 4 {
		t.Fatal("issues removed")
	}
	if res.HourlyDeleted != 9 { // 8 old events, each its own hour, plus the manual row
		t.Fatalf("hourly deleted %d", res.HourlyDeleted)
	}
	if got := e.int(`SELECT count(*) FROM activity_log WHERE action = 'retention.run' AND actor_type = 'system' AND actor_name = 'retention'
		AND json_extract(details, '$.events_deleted') = 9`); got != 1 {
		t.Fatal("retention activity entry missing or wrong")
	}
	// Second run: nothing to do, still one entry per run.
	res2, err := job.RunOnce(context.Background())
	if err != nil || res2.EventsDeleted != 0 {
		t.Fatal(res2, err)
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'retention.run'`) != 2 {
		t.Fatal("entry per run")
	}
}

func TestRetentionVacuumsAndPrunesActivity(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 40; i++ {
		e.ingest(evOpt{at: day(400), userID: fmt.Sprint(i)})
	}
	e.exec(`UPDATE organisation SET activity_retention_days = 30`)
	e.exec(`INSERT INTO activity_log (created_at, actor_type, actor_name, action, target_type, details)
		VALUES (?, 'system', 'test', 'old.thing', 'org', '{}'), (?, 'system', 'test', 'new.thing', 'org', '{}')`, day(60).UnixMilli(), day(1).UnixMilli())
	job := retention.New(e.d, e.clk, retention.Options{ChunkSize: 10})
	res, err := job.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.EventsDeleted != 40 || res.ActivityDeleted < 1 {
		t.Fatalf("%+v", res)
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'old.thing'`) != 0 || e.int(`SELECT count(*) FROM activity_log WHERE action = 'new.thing'`) != 1 {
		t.Fatal("activity retention")
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.create'`) != 1 {
		t.Fatal("recent issue.create row pruned")
	}
	if res.VacuumPages == 0 || e.int(`PRAGMA freelist_count`) != 0 {
		t.Fatalf("freelist not handed back: vacuumed %d pages", res.VacuumPages)
	}
}

func TestEraseAndExportByUser(t *testing.T) {
	e := newEnv(t)
	// u-1 appears in two projects, by id and (on another event) by email only; others must stay.
	e.ingest(evOpt{userID: "u-1", at: day(2)})
	e.ingest(evOpt{userID: "u-1", at: day(1)})
	e.ingest(evOpt{project: 2, userID: "u-1", fn: "api_fn"})
	e.ingest(evOpt{email: "u1@example.test", fn: "mail", at: day(3)})
	e.ingest(evOpt{userID: "u-2"})
	e.ingest(evOpt{userID: "u-2", fn: "mail"})
	e.ingest(evOpt{fn: "nouser"})

	subject := retention.Subject{Identifiers: []string{"u-1", "u1@example.test"}}

	var buf bytes.Buffer
	eraser := retention.NewEraser(e.d, e.clk, 2)
	exp, err := eraser.Export(context.Background(), alice, subject, &buf)
	if err != nil || exp.Events != 4 {
		t.Fatal(exp, err)
	}
	sc := bufio.NewScanner(&buf)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	lines := 0
	projects := map[int64]int{}
	for sc.Scan() {
		var rec struct {
			EventID   string `json:"event_id"`
			ProjectID int64  `json:"project_id"`
			Payload   struct {
				Message string `json:"message"`
				User    struct {
					ID    string `json:"id"`
					Email string `json:"email"`
				} `json:"user"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("line %d: %v", lines, err)
		}
		if len(rec.EventID) != 32 || rec.Payload.Message == "" {
			t.Fatalf("record %+v", rec)
		}
		if rec.Payload.User.ID != "u-1" && rec.Payload.User.Email != "u1@example.test" {
			t.Fatalf("exported another user's event: %+v", rec)
		}
		projects[rec.ProjectID]++
		lines++
	}
	if lines != 4 || projects[1] != 3 || projects[2] != 1 {
		t.Fatalf("lines %d projects %v", lines, projects)
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'user.export' AND json_extract(details, '$.events') = 4 AND json_extract(details, '$.complete') = 1`) != 1 {
		t.Fatal("export entry")
	}

	timesBefore := e.int(`SELECT sum(times_seen) FROM issues`)
	usersBefore := e.int(`SELECT sum(user_count) FROM issues`)
	res, err := eraser.Erase(context.Background(), alice, subject)
	if err != nil {
		t.Fatal(err)
	}
	if res.EventsDeleted != 4 || res.IssueUsersDeleted != 3 || res.IssuesAdjusted != 3 {
		t.Fatalf("%+v", res)
	}
	// Remaining: u-2's two events and the user-less one.
	if got := e.int(`SELECT count(*) FROM events`); got != 3 {
		t.Fatalf("events left %d", got)
	}
	if e.int(`SELECT count(*) FROM events WHERE user_hash = ?`, et.UserHash("id:u-1")) != 0 {
		t.Fatal("u-1 events remain")
	}
	if e.int(`SELECT count(*) FROM issue_users WHERE user_hash IN (?, ?)`, et.UserHash("id:u-1"), et.UserHash("email:u1@example.test")) != 0 {
		t.Fatal("issue_users remain")
	}
	if got := e.int(`SELECT sum(user_count) FROM issues`); got != usersBefore-3 {
		t.Fatalf("user_count %d want %d", got, usersBefore-3)
	}
	if got := e.int(`SELECT sum(times_seen) FROM issues`); got != timesBefore {
		t.Fatal("times_seen changed")
	}
	if e.int(`SELECT count(*) FROM issue_users`) != 2 {
		t.Fatal("other users' rows touched")
	}
	// One entry, no identifier in it.
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'user.erase' AND json_extract(details, '$.events_deleted') = 4`) != 1 {
		t.Fatal("erase entry")
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE details LIKE '%u-1%' OR details LIKE '%example.test%'`) != 0 {
		t.Fatal("identifier written to the activity log")
	}
	if _, err := eraser.Erase(context.Background(), alice, retention.Subject{}); err == nil {
		t.Fatal("empty subject accepted")
	}
}
