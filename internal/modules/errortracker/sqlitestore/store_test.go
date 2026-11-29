package sqlitestore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

var t0 = time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)

func newDB(tb testing.TB) *db.DB {
	tb.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(tb.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		tb.Fatal(err)
	}
	now := t0.UnixMilli()
	err = d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for _, slug := range []string{"web-shop", "api", "worker"} {
			if _, err := tx.Tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES (?, ?, ?, ?)`,
				slug, slug, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

type evOpt struct {
	project     int64
	n           int // event id seed
	typ, fn     string
	user        string
	release     string
	environment string
	tags        map[string]string
	at          time.Time
}

func eventID(n int) string { return fmt.Sprintf("%032x", n+1) }

func mkEvent(o evOpt) *ingest.EventItem {
	if o.project == 0 {
		o.project = 1
	}
	if o.typ == "" {
		o.typ = "KeyError"
	}
	if o.fn == "" {
		o.fn = "add_item"
	}
	if o.at.IsZero() {
		o.at = t0
	}
	tags := map[string]string{"level": "error"}
	for k, v := range o.tags {
		tags[k] = v
	}
	if o.user != "" {
		tags["user"] = "id:" + o.user
	}
	frames := []any{map[string]any{"filename": "shop/cart.py", "module": "shop.cart", "function": o.fn, "lineno": 42}}
	payload, _ := json.Marshal(map[string]any{
		"event_id": eventID(o.n), "level": "error", "platform": "python",
		"exception": map[string]any{"values": []any{map[string]any{"type": o.typ, "value": "'sku-7'",
			"stacktrace": map[string]any{"frames": frames}}}},
		"tags": tags,
	})
	return &ingest.EventItem{
		UnitMeta: ingest.UnitMeta{ProjectID: o.project, KeyID: 1, Received: o.at},
		Record: ingest.EventRecord{EventID: eventID(o.n), Timestamp: o.at, Received: o.at, Level: "error", Platform: "python",
			Release: o.release, Environment: o.environment, Handled: true, UserID: o.user, Tags: tags,
			Exception: &ingest.ExceptionInfo{Type: o.typ, Value: "'sku-7'"},
			Frame:     &ingest.FrameInfo{Filename: "shop/cart.py", Module: "shop.cart", Function: o.fn}},
		Payload: payload,
	}
}

type recPub struct {
	mu     sync.Mutex
	events []eventbus.Event
}

func (p *recPub) Publish(_ context.Context, evs ...eventbus.Event) error {
	p.mu.Lock()
	p.events = append(p.events, evs...)
	p.mu.Unlock()
	return nil
}

func (p *recPub) count(topic string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, e := range p.events {
		if e.EventName() == topic {
			n++
		}
	}
	return n
}

type harness struct {
	t     *testing.T
	d     *db.DB
	clk   *clock.Fake
	store *sqlitestore.Store
	pub   *recPub
}

func newHarness(t *testing.T, tagCap int) *harness {
	d := newDB(t)
	clk := clock.NewFake(t0)
	st := sqlitestore.New(d, et.StoreConfig{Clock: clk, Logger: slog.New(slog.DiscardHandler), TagValueCap: tagCap})
	return &harness{t: t, d: d, clk: clk, store: st, pub: &recPub{}}
}

// batch runs one writer over the units (as separate envelopes) and closes it (drain).
func (h *harness) batch(units ...ingest.WorkUnit) et.WriterStats {
	h.t.Helper()
	q := et.NewQueue(1000)
	w := et.NewWriter(q, et.WriterDeps{Store: h.store, Publisher: h.pub, Logger: slog.New(slog.DiscardHandler)},
		et.WriterConfig{FlushInterval: 5 * time.Millisecond, Processors: 1})
	w.Start()
	if !q.TryEnqueue(units) {
		h.t.Fatal("enqueue refused")
	}
	if err := w.Close(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	return w.Stats()
}

func (h *harness) int(q string, args ...any) int64 {
	h.t.Helper()
	var v int64
	if err := h.d.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
	return v
}

func (h *harness) str(q string, args ...any) string {
	h.t.Helper()
	var v string
	if err := h.d.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
	return v
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	err := h.d.Write(context.Background(), func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.Tx.ExecContext(ctx, q, args...)
		return err
	})
	if err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

func TestWriterStoresGroupsAndDedupes(t *testing.T) {
	h := newHarness(t, 0)
	st := h.batch(
		mkEvent(evOpt{n: 1, user: "u1", release: "web-shop@1.0.0", environment: "production", tags: map[string]string{"browser.name": "Firefox"}}),
		mkEvent(evOpt{n: 2, user: "u2", release: "web-shop@1.0.0", environment: "production", tags: map[string]string{"browser.name": "Chrome"}, at: t0.Add(2 * time.Hour)}),
		mkEvent(evOpt{n: 1, user: "u1"}),             // duplicate inside the batch
		mkEvent(evOpt{n: 3, fn: "remove_item"}),      // second issue, same project
		mkEvent(evOpt{n: 1, project: 2, user: "u1"}), // same event id, other project: not a duplicate
		mkEvent(evOpt{n: 4, project: 2, user: "u1"}),
	)
	if st.Events != 5 || st.Duplicates != 1 {
		t.Fatalf("stats %+v", st)
	}
	// Next batch: a resend of event 2 and a new event of issue 1 with a known user.
	st = h.batch(mkEvent(evOpt{n: 2, user: "u2"}), mkEvent(evOpt{n: 5, user: "u1", tags: map[string]string{"browser.name": "Firefox"}}))
	if st.Events != 1 || st.Duplicates != 1 {
		t.Fatalf("second batch stats %+v", st)
	}

	if n := h.int(`SELECT count(*) FROM issues`); n != 3 {
		t.Fatalf("issues = %d, want 3", n)
	}
	var times, users, short, first, last int64
	err := h.d.Read().QueryRowContext(context.Background(), `SELECT times_seen, user_count, short_id, first_seen, last_seen
		FROM issues WHERE project_id = 1 AND culprit = 'shop.cart in add_item'`).Scan(&times, &users, &short, &first, &last)
	if err != nil {
		t.Fatal(err)
	}
	if times != 3 || users != 2 || short != 1 || first != t0.UnixMilli() || last != t0.Add(2*time.Hour).UnixMilli() {
		t.Errorf("issue 1: times %d users %d short %d first %d last %d", times, users, short, first, last)
	}
	if s := h.int(`SELECT short_id FROM issues WHERE project_id = 1 AND culprit = 'shop.cart in remove_item'`); s != 2 {
		t.Errorf("second issue short id = %d", s)
	}
	if s := h.int(`SELECT short_id FROM issues WHERE project_id = 2`); s != 1 {
		t.Errorf("project 2 short id = %d", s)
	}
	if n := h.int(`SELECT last_short_id FROM projects WHERE id = 1`); n != 2 {
		t.Errorf("last_short_id = %d", n)
	}
	if n := h.int(`SELECT count(*) FROM events`); n != 6 {
		t.Errorf("events = %d, want 6", n)
	}
	// Payload round trip.
	var blob []byte
	if err := h.d.Read().QueryRowContext(context.Background(), `SELECT payload FROM events WHERE id = 1`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if raw, err := et.DecodePayload(blob); err != nil || !json.Valid(raw) {
		t.Errorf("payload: %v", err)
	}
	// Tags: counted per value, never the user tag.
	if n := h.int(`SELECT times_seen FROM issue_tag_values WHERE key = 'browser.name' AND value = 'Firefox'`); n != 2 {
		t.Errorf("Firefox times_seen = %d", n)
	}
	if n := h.int(`SELECT count(*) FROM issue_tag_values WHERE key = 'user'`); n != 0 {
		t.Errorf("user tag stored %d times", n)
	}
	if n := h.int(`SELECT values_seen FROM issue_tag_keys k JOIN issues i ON i.id = k.issue_id
		WHERE i.short_id = 1 AND i.project_id = 1 AND k.key = 'browser.name'`); n != 2 {
		t.Errorf("values_seen = %d", n)
	}
	if n := h.int(`SELECT k.times_seen FROM issue_tag_keys k JOIN issues i ON i.id = k.issue_id
		WHERE i.short_id = 1 AND i.project_id = 1 AND k.key = 'level'`); n != 3 {
		t.Errorf("level key times_seen = %d", n)
	}
	// Hourly counts: two hours for issue 1.
	if n := h.int(`SELECT count(*) FROM issue_hourly_counts h JOIN issues i ON i.id = h.issue_id WHERE i.project_id = 1 AND i.short_id = 1`); n != 2 {
		t.Errorf("hourly rows = %d", n)
	}
	// Release and environment per project.
	if n := h.int(`SELECT new_issues FROM release_projects WHERE project_id = 1`); n != 1 {
		t.Errorf("release new_issues = %d", n)
	}
	if n := h.int(`SELECT count(*) FROM environment_projects`); n != 1 {
		t.Errorf("environment_projects = %d", n)
	}
	if n := h.int(`SELECT count(*) FROM issue_users`); n != 3 {
		t.Errorf("issue_users = %d", n)
	}
	if n := h.pub.count(et.TopicIssueCreated); n != 3 {
		t.Errorf("IssueCreated published %d times", n)
	}
}

func TestRegressionAndResolvedInRelease(t *testing.T) {
	h := newHarness(t, 0)
	h.batch(mkEvent(evOpt{n: 1, release: "1.0"}), mkEvent(evOpt{n: 2, fn: "b", release: "1.0"}), mkEvent(evOpt{n: 3, fn: "c", release: "1.0"}))
	h.batch(mkEvent(evOpt{n: 4, fn: "d", release: "2.0"})) // release 2.0 now exists (newer)
	rel1 := h.int(`SELECT id FROM releases WHERE version = '1.0'`)
	now := t0.UnixMilli()
	// a: resolved now; b: resolved in release 1.0; c: resolved in next release, not yet out.
	h.exec(`UPDATE issues SET status = 'resolved', resolution = 'now', resolved_at = ? WHERE culprit LIKE '% in add_item'`, now)
	h.exec(`UPDATE issues SET status = 'resolved', resolution = 'in_release', resolved_in_release_id = ?, resolved_at = ? WHERE culprit LIKE '% in b'`, rel1, now)
	h.exec(`UPDATE issues SET status = 'resolved', resolution = 'in_next_release', resolved_at = ? WHERE culprit LIKE '% in c'`, now)

	h.clk.Advance(time.Minute)
	h.batch(mkEvent(evOpt{n: 10, release: "1.0"}), mkEvent(evOpt{n: 11, fn: "b", release: "1.0"}), mkEvent(evOpt{n: 12, fn: "c", release: "1.0"}))
	status := func(fn string) string {
		return h.str(`SELECT status FROM issues WHERE culprit LIKE ?`, "% in "+fn)
	}
	if status("add_item") != "unresolved" || status("b") != "resolved" || status("c") != "resolved" {
		t.Fatalf("after old-release events: %s %s %s", status("add_item"), status("b"), status("c"))
	}
	if got := h.int(`SELECT regressed_at FROM issues WHERE culprit LIKE '% in add_item'`); got != t0.Add(time.Minute).UnixMilli() {
		t.Errorf("regressed_at = %d", got)
	}
	if n := h.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.regress' AND actor_type = 'system' AND target_type = 'issue'`); n != 1 {
		t.Errorf("regress activity rows = %d", n)
	}
	if h.pub.count(et.TopicIssueRegressed) != 1 {
		t.Errorf("IssueRegressed published %d times", h.pub.count(et.TopicIssueRegressed))
	}
	// An event in the newer release regresses b.
	h.batch(mkEvent(evOpt{n: 13, fn: "b", release: "2.0"}))
	if status("b") != "unresolved" {
		t.Errorf("b after a newer release: %s", status("b"))
	}
	if n := h.int(`SELECT count(*) FROM issues WHERE status = 'unresolved' AND resolution IS NULL AND resolved_at IS NULL AND regressed_at IS NOT NULL`); n != 2 {
		t.Errorf("regressed issues = %d", n)
	}
}

func TestUnsnooze(t *testing.T) {
	h := newHarness(t, 0)
	h.batch(mkEvent(evOpt{n: 1}))
	h.exec(`UPDATE issues SET status = 'ignored', ignore_until_times_seen = 3`)
	h.batch(mkEvent(evOpt{n: 2}))
	if s := h.str(`SELECT status FROM issues`); s != "ignored" {
		t.Fatalf("status after 2 events = %s", s)
	}
	h.batch(mkEvent(evOpt{n: 3}))
	if s := h.str(`SELECT status FROM issues`); s != "unresolved" {
		t.Fatalf("status after 3 events = %s", s)
	}
	if n := h.int(`SELECT count(*) FROM issues WHERE ignore_until_times_seen IS NULL AND regressed_at IS NULL`); n != 1 {
		t.Error("snooze fields not cleared")
	}
	if d := h.str(`SELECT details FROM activity_log WHERE action = 'issue.unsnooze'`); d != `{"previous_status":"ignored","reason":"times_seen"}` {
		t.Errorf("activity details %s", d)
	}
	// Time-based snooze, reached by the clock.
	h.exec(`UPDATE issues SET status = 'ignored', ignore_until = ?`, t0.Add(time.Hour).UnixMilli())
	h.batch(mkEvent(evOpt{n: 4}))
	if s := h.str(`SELECT status FROM issues`); s != "ignored" {
		t.Fatalf("status before until = %s", s)
	}
	h.clk.Advance(2 * time.Hour)
	h.batch(mkEvent(evOpt{n: 5}))
	if s := h.str(`SELECT status FROM issues`); s != "unresolved" {
		t.Fatalf("status after until = %s", s)
	}
	if h.pub.count(et.TopicIssueUnsnoozed) != 2 {
		t.Errorf("IssueUnsnoozed published %d", h.pub.count(et.TopicIssueUnsnoozed))
	}
}

func TestTagValueCap(t *testing.T) {
	h := newHarness(t, 3)
	var units []ingest.WorkUnit
	for i := range 5 {
		units = append(units, mkEvent(evOpt{n: i, tags: map[string]string{"sku": fmt.Sprintf("sku-%d", i)}}))
	}
	h.batch(units...)
	rows := func() map[string]int64 {
		rs, err := h.d.Read().QueryContext(context.Background(), `SELECT value, times_seen FROM issue_tag_values WHERE key = 'sku'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		out := map[string]int64{}
		for rs.Next() {
			var v string
			var n int64
			_ = rs.Scan(&v, &n)
			out[v] = n
		}
		return out
	}
	got := rows()
	if len(got) != 4 || got[et.OtherTagValue] != 2 || got["sku-0"] != 1 {
		t.Fatalf("values after cap: %v", got)
	}
	if n := h.int(`SELECT values_seen FROM issue_tag_keys WHERE key = 'sku'`); n != 4 {
		t.Errorf("values_seen = %d", n)
	}
	// Existing values keep counting, new ones fold.
	h.batch(mkEvent(evOpt{n: 10, tags: map[string]string{"sku": "sku-1"}}), mkEvent(evOpt{n: 11, tags: map[string]string{"sku": "sku-99"}}))
	got = rows()
	if len(got) != 4 || got["sku-1"] != 2 || got[et.OtherTagValue] != 3 {
		t.Errorf("values after second batch: %v", got)
	}
	if n := h.int(`SELECT times_seen FROM issue_tag_keys WHERE key = 'sku'`); n != 7 {
		t.Errorf("key times_seen = %d", n)
	}
}

func TestDrainOnClose(t *testing.T) {
	h := newHarness(t, 0)
	q := et.NewQueue(10000)
	w := et.NewWriter(q, et.WriterDeps{Store: h.store, Logger: slog.New(slog.DiscardHandler)}, et.WriterConfig{BatchSize: 5000})
	w.Start()
	for i := range 300 {
		if !q.TryEnqueue([]ingest.WorkUnit{mkEvent(evOpt{n: i, fn: fmt.Sprintf("f%d", i%7)})}) {
			t.Fatal("enqueue refused")
		}
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := h.int(`SELECT count(*) FROM events`); n != 300 {
		t.Errorf("events after drain = %d, want 300", n)
	}
	if q.TryEnqueue([]ingest.WorkUnit{mkEvent(evOpt{n: 999})}) {
		t.Error("enqueue after Close must be refused")
	}
}

func TestFlushWithin250ms(t *testing.T) {
	h := newHarness(t, 0)
	q := et.NewQueue(100)
	w := et.NewWriter(q, et.WriterDeps{Store: h.store, Logger: slog.New(slog.DiscardHandler)}, et.WriterConfig{})
	w.Start()
	defer func() { _ = w.Close(context.Background()) }()
	start := time.Now()
	q.TryEnqueue([]ingest.WorkUnit{mkEvent(evOpt{n: 1})})
	for time.Since(start) < 2*time.Second {
		if w.Stats().Events == 1 {
			if d := time.Since(start); d > 400*time.Millisecond {
				t.Errorf("flushed after %v", d)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("a partial batch was not flushed")
}

func TestBackPressureAllOrNothing(t *testing.T) {
	q := et.NewQueue(3)
	two := []ingest.WorkUnit{mkEvent(evOpt{n: 1}), mkEvent(evOpt{n: 2})}
	if !q.TryEnqueue(two) {
		t.Fatal("first envelope refused")
	}
	if q.TryEnqueue(two) {
		t.Fatal("an envelope that does not fit must be refused whole")
	}
	if q.Len() != 2 {
		t.Fatalf("len = %d after refused envelope", q.Len())
	}
	if !q.TryEnqueue(two[:1]) {
		t.Fatal("one unit still fits")
	}
	if q.TryEnqueue(two[:1]) {
		t.Fatal("full queue must refuse")
	}
	// Draining frees room.
	h := newHarness(t, 0)
	w := et.NewWriter(q, et.WriterDeps{Store: h.store, Logger: slog.New(slog.DiscardHandler)}, et.WriterConfig{})
	w.Start()
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q.Len() != 0 || w.Stats().Events != 2 || w.Stats().Duplicates != 1 {
		t.Errorf("after drain: len %d stats %+v", q.Len(), w.Stats())
	}
}

func TestConcurrentEnqueueNeverExceedsCapacity(t *testing.T) {
	q := et.NewQueue(100)
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				units := []ingest.WorkUnit{mkEvent(evOpt{n: g*1000 + i}), mkEvent(evOpt{n: g*1000 + i + 500})}
				if q.TryEnqueue(units) {
					mu.Lock()
					accepted += 2
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if accepted != 100 || q.Len() != 100 {
		t.Errorf("accepted %d, len %d; want 100", accepted, q.Len())
	}
}

func TestNonEventUnitsReachHooks(t *testing.T) {
	h := newHarness(t, 0)
	var got []ingest.WorkUnit
	hook := et.UnitHandlerFunc(func(_ context.Context, u []ingest.WorkUnit) error {
		got = append(got, u...)
		return nil
	})
	q := et.NewQueue(10)
	w := et.NewWriter(q, et.WriterDeps{Store: h.store, CheckIns: hook, Logger: slog.New(slog.DiscardHandler)}, et.WriterConfig{})
	w.Start()
	q.TryEnqueue([]ingest.WorkUnit{
		&ingest.CheckInItem{UnitMeta: ingest.UnitMeta{ProjectID: 1}, Record: ingest.CheckInRecord{MonitorSlug: "nightly", Status: "ok"}},
		&ingest.SessionItem{UnitMeta: ingest.UnitMeta{ProjectID: 1}},
		&ingest.ClientReportItem{UnitMeta: ingest.UnitMeta{ProjectID: 1}},
		mkEvent(evOpt{n: 1}),
	})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := w.Stats()
	if len(got) != 1 || st.OtherUnits != 3 || st.DroppedOther != 2 || st.Events != 1 {
		t.Errorf("hooks: got %d check-ins, stats %+v", len(got), st)
	}
}

func TestDeletedProjectDropsOnlyItsEvents(t *testing.T) {
	h := newHarness(t, 0)
	st := h.batch(mkEvent(evOpt{n: 1, project: 99}), mkEvent(evOpt{n: 2}))
	if st.Events != 1 || st.Failed != 1 {
		t.Errorf("stats %+v", st)
	}
}

// A failed transaction must leave no cache entry behind: the next batch recreates the issue properly.
func TestFailedBatchLeavesCachesClean(t *testing.T) {
	h := newHarness(t, 0)
	good, err := et.Prepare(mkEvent(evOpt{n: 1, release: "9.9"}))
	if err != nil {
		t.Fatal(err)
	}
	bad := *good
	bad.EventID[0] ^= 0xff
	bad.Level = "bogus" // violates the events.level CHECK after the issue row was inserted
	if _, err := h.store.WriteEvents(context.Background(), []*et.PreparedEvent{good, &bad}); err == nil {
		t.Fatal("poisoned batch must fail")
	}
	res, err := h.store.WriteEvents(context.Background(), []*et.PreparedEvent{good})
	if err != nil {
		t.Fatal(err)
	}
	if res.Inserted != 1 || len(res.Created) != 1 {
		t.Errorf("after rollback: %+v", res)
	}
	if n := h.int(`SELECT count(*) FROM issues`); n != 1 {
		t.Errorf("issues = %d", n)
	}
}

// The writer isolates a poisoned event by splitting the batch; the rest is stored.
func TestWriterSplitsFailingBatch(t *testing.T) {
	h := newHarness(t, 0)
	store := &poisonStore{Store: h.store}
	q := et.NewQueue(100)
	w := et.NewWriter(q, et.WriterDeps{Store: store, Logger: slog.New(slog.DiscardHandler)}, et.WriterConfig{BatchSize: 100})
	w.Start()
	var units []ingest.WorkUnit
	for i := range 8 {
		units = append(units, mkEvent(evOpt{n: i}))
	}
	q.TryEnqueue(units)
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := w.Stats(); st.Events != 7 || st.Failed != 1 {
		t.Errorf("stats %+v", st)
	}
}

type poisonStore struct{ *sqlitestore.Store }

func (p *poisonStore) WriteEvents(ctx context.Context, evs []*et.PreparedEvent) (et.WriteResult, error) {
	for _, e := range evs {
		if e.EventIDHex == eventID(5) {
			cp := *e
			cp.Level = "bogus"
			evs = append(append([]*et.PreparedEvent(nil), evs...), &cp)
			cp.EventID[15] ^= 0xff
			break
		}
	}
	return p.Store.WriteEvents(ctx, evs)
}

func TestStoreDriverRegistered(t *testing.T) {
	d := newDB(t)
	if _, err := et.StoreDrivers.Open(db.Engine, et.StoreConfig{DB: d}); err != nil {
		t.Fatal(err)
	}
	if _, err := et.StoreDrivers.Open(db.Engine, et.StoreConfig{DB: "nope"}); err == nil {
		t.Fatal("wrong DB type must fail")
	}
}

type discardFn func(e *et.PreparedEvent) bool

func (f discardFn) DiscardEvent(_ context.Context, e *et.PreparedEvent) bool { return f(e) }

func TestDiscardedHashIsNotStored(t *testing.T) {
	h := newHarness(t, 0)
	drop, err := et.Prepare(mkEvent(evOpt{n: 1, fn: "remove_item"}))
	if err != nil {
		t.Fatal(err)
	}
	q := et.NewQueue(10)
	w := et.NewWriter(q, et.WriterDeps{Store: h.store, Logger: slog.New(slog.DiscardHandler),
		Discards: discardFn(func(e *et.PreparedEvent) bool { return e.Group.Hash == drop.Group.Hash })}, et.WriterConfig{})
	w.Start()
	q.TryEnqueue([]ingest.WorkUnit{mkEvent(evOpt{n: 1, fn: "remove_item"}), mkEvent(evOpt{n: 2})})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := w.Stats(); st.Events != 1 || st.Discarded != 1 {
		t.Fatalf("stats %+v", st)
	}
	if n := h.int(`SELECT count(*) FROM issues`); n != 1 {
		t.Fatalf("issues = %d, want 1", n)
	}
}
