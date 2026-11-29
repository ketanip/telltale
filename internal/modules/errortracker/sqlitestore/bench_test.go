package sqlitestore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"testing"
	"time"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Realistic made-up events: 3 projects, 200 issues (distinct stacks), 2,000 end users, 3 releases,
// 2 environments, 9 tags per event, ~5.5 KiB payloads (≈0.8 KiB after zstd) with a 12-frame stack, breadcrumbs and contexts.

const (
	benchIssues = 200
	benchUsers  = 2000
)

var (
	benchReleases = []string{"web-shop@4.1.0", "web-shop@4.2.0", "web-shop@4.2.1"}
	benchEnvs     = []string{"production", "staging"}
	benchBrowsers = []string{"Chrome", "Firefox", "Safari", "Edge"}
	benchOS       = []string{"Windows", "macOS", "Linux", "Android", "iOS"}
	benchURLs     = []string{"/cart", "/checkout", "/product/{id}", "/search", "/account", "/orders"}
)

type benchTemplate struct {
	payload []byte
	typ     string
	fn      string
}

func benchTemplates() []benchTemplate {
	out := make([]benchTemplate, benchIssues)
	for i := range out {
		frames := make([]any, 12)
		for f := range frames {
			inApp := f >= 6
			frames[f] = map[string]any{
				"filename": fmt.Sprintf("app/module_%d/file_%d.py", i%17, f), "module": fmt.Sprintf("app.module_%d.file_%d", i%17, f),
				"function": fmt.Sprintf("handler_%d_%d", i, f), "lineno": 10 + f, "in_app": inApp,
				"context_line": "    result = process(order, amount)", "pre_context": []string{"def x():", "    pass"},
				"post_context": []string{"    return result"}, "vars": map[string]any{"order": "'ord-42'", "amount": "1999"},
			}
		}
		crumbs := make([]any, 15)
		for c := range crumbs {
			crumbs[c] = map[string]any{"timestamp": "2026-11-29T10:00:00Z", "category": "http", "message": fmt.Sprintf("GET /api/item/%d", c), "level": "info"}
		}
		typ := []string{"KeyError", "ValueError", "TypeError", "TimeoutError"}[i%4]
		p := map[string]any{
			"level": "error", "platform": "python", "release": benchReleases[i%3], "environment": benchEnvs[i%2],
			"exception": map[string]any{"values": []any{map[string]any{"type": typ, "value": fmt.Sprintf("failure %d for order", i),
				"mechanism": map[string]any{"type": "generic", "handled": true}, "stacktrace": map[string]any{"frames": frames}}}},
			"breadcrumbs": map[string]any{"values": crumbs},
			"contexts": map[string]any{"runtime": map[string]any{"name": "CPython", "version": "3.13.15"},
				"os": map[string]any{"name": "Linux", "version": "6.1"}, "trace": map[string]any{"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "span_id": "00f067aa0ba902b7"}},
			"request": map[string]any{"url": "https://shop.example.com/checkout", "method": "POST"},
			"sdk":     map[string]any{"name": "sentry.python", "version": "3.0.1"},
		}
		b, _ := json.Marshal(p)
		out[i] = benchTemplate{payload: b, typ: typ, fn: fmt.Sprintf("handler_%d_11", i)}
	}
	return out
}

func benchEvent(tpls []benchTemplate, r *rand.Rand, n int, base time.Time) *ingest.EventItem {
	i := r.IntN(len(tpls))
	t := tpls[i]
	at := base.Add(time.Duration(r.IntN(3600)) * time.Second)
	user := fmt.Sprintf("user-%d", r.IntN(benchUsers))
	rel, env := benchReleases[i%3], benchEnvs[i%2]
	tags := map[string]string{
		"level": "error", "environment": env, "release": rel, "handled": "yes",
		"browser.name": benchBrowsers[r.IntN(len(benchBrowsers))], "os.name": benchOS[r.IntN(len(benchOS))],
		"runtime.name": "CPython", "url": "https://shop.example.com" + benchURLs[r.IntN(len(benchURLs))],
		"feature": []string{"checkout", "search", "cart"}[r.IntN(3)], "user": "id:" + user,
	}
	return &ingest.EventItem{
		UnitMeta: ingest.UnitMeta{ProjectID: int64(1 + i%3), KeyID: 1, Received: at},
		Record: ingest.EventRecord{EventID: fmt.Sprintf("%032x", n+1), Timestamp: at, Received: at, Level: "error",
			Platform: "python", Release: rel, Environment: env, Handled: true, UserID: user, Tags: tags,
			Exception: &ingest.ExceptionInfo{Type: t.typ, Value: "failure for order"},
			Frame:     &ingest.FrameInfo{Filename: "app/x.py", Module: "app.x", Function: t.fn}},
		Payload: t.payload,
	}
}

// BenchmarkBatchWriter is the whole pipeline: queue → processors (grouping, zstd) → single writer →
// SQLite, b.N events, including the final drain. Run with an explicit count, e.g.
//
//	go test ./internal/modules/errortracker/sqlitestore -run '^$' -bench BatchWriter -benchtime 100000x
func BenchmarkBatchWriter(b *testing.B) {
	d := newDB(b)
	store := sqlitestore.New(d, et.StoreConfig{Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler)})
	tpls := benchTemplates()
	r := rand.New(rand.NewPCG(1, 2))
	events := make([]*ingest.EventItem, b.N)
	for i := range events {
		events[i] = benchEvent(tpls, r, i, t0)
	}
	q := et.NewQueue(et.DefaultQueueSize)
	w := et.NewWriter(q, et.WriterDeps{Store: store, Logger: slog.New(slog.DiscardHandler)}, et.WriterConfig{})
	b.ReportAllocs()
	b.ResetTimer()
	start := time.Now()
	w.Start()
	for _, e := range events {
		for !q.TryEnqueue([]ingest.WorkUnit{e}) {
			time.Sleep(50 * time.Microsecond) // back-pressure: the queue is full
		}
	}
	if err := w.Close(context.Background()); err != nil {
		b.Fatal(err)
	}
	el := time.Since(start)
	b.StopTimer()
	st := w.Stats()
	if st.Events != int64(b.N) {
		b.Fatalf("stored %d of %d events (%+v)", st.Events, b.N, st)
	}
	b.ReportMetric(float64(b.N)/el.Seconds(), "events/s")
	b.ReportMetric(float64(st.Batches), "batches")
	var raw, packed float64
	if err := d.Read().QueryRowContext(context.Background(), `SELECT avg(payload_size), avg(length(payload)) FROM events`).Scan(&raw, &packed); err == nil {
		b.ReportMetric(raw, "payload-B")
		b.ReportMetric(packed, "zstd-B")
	}
}

// BenchmarkStoreWriteEvents is the SQLite transaction alone: prepared batches of 1,000 events.
func BenchmarkStoreWriteEvents(b *testing.B) {
	d := newDB(b)
	store := sqlitestore.New(d, et.StoreConfig{Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler)})
	tpls := benchTemplates()
	r := rand.New(rand.NewPCG(3, 4))
	prepared := make([]*et.PreparedEvent, b.N)
	for i := range prepared {
		p, err := et.Prepare(benchEvent(tpls, r, i, t0))
		if err != nil {
			b.Fatal(err)
		}
		prepared[i] = p
	}
	b.ReportAllocs()
	b.ResetTimer()
	start := time.Now()
	for i := 0; i < len(prepared); i += et.DefaultBatchSize {
		if _, err := store.WriteEvents(context.Background(), prepared[i:min(i+et.DefaultBatchSize, len(prepared))]); err != nil {
			b.Fatal(err)
		}
	}
	el := time.Since(start)
	b.StopTimer()
	b.ReportMetric(float64(b.N)/el.Seconds(), "events/s")
}

// BenchmarkPrepare is grouping plus zstd for one event (done in parallel by the processors).
// BenchmarkPrepareParallel is Prepare from the writer's processors at once (run with -cpu 4 for the
// default 4 processors); it shows contention on shared state such as the zstd encoder (P2).
func BenchmarkPrepareParallel(b *testing.B) {
	tpls := benchTemplates()
	ev := benchEvent(tpls, rand.New(rand.NewPCG(5, 6)), 1, t0)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := et.Prepare(ev); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

func BenchmarkPrepare(b *testing.B) {
	tpls := benchTemplates()
	r := rand.New(rand.NewPCG(5, 6))
	ev := benchEvent(tpls, r, 1, t0)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := et.Prepare(ev); err != nil {
			b.Fatal(err)
		}
	}
}
