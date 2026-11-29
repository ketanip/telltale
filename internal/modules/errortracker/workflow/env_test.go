package workflow_test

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
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

var t0 = time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)

var (
	alice = activity.UserActor(1, "alice", activity.ViaUI)
	bob   = activity.UserActor(2, "bob", activity.ViaAPI)
	bot   = activity.AgentActor(9, "claude-fixer", activity.ViaMCP, activity.TrustFull)
)

type env struct {
	t     *testing.T
	d     *db.DB
	clk   *clock.Fake
	store *sqlitestore.Store
	svc   *workflow.Service
	n     int
	inv   *invalidations
}

type invalidations struct {
	mu       sync.Mutex
	projects []int64
}

func (i *invalidations) InvalidateProject(id int64) {
	i.mu.Lock()
	i.projects = append(i.projects, id)
	i.mu.Unlock()
}

type pubRec struct {
	mu  sync.Mutex
	evs []eventbus.Event
}

func (p *pubRec) Publish(_ context.Context, e ...eventbus.Event) error {
	p.mu.Lock()
	p.evs = append(p.evs, e...)
	p.mu.Unlock()
	return nil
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
	err = d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for _, slug := range []string{"web-shop", "api"} {
			if _, err := tx.Tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, slug, slug, now, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(t0)
	store := sqlitestore.New(d, et.StoreConfig{Clock: clk, Logger: slog.New(slog.DiscardHandler)})
	inv := &invalidations{}
	svc := workflow.New(d, clk, workflow.Deps{Cache: store, Projects: inv, Logger: slog.New(slog.DiscardHandler)})
	return &env{t: t, d: d, clk: clk, store: store, svc: svc, inv: inv}
}

type evOpt struct {
	project int64
	typ, fn string
	user    string
	release string
	url     string
	file    string
	tags    map[string]string
	at      time.Time
}

// ingest stores one event through the real store and returns its issue id.
func (e *env) ingest(o evOpt) int64 {
	e.t.Helper()
	return e.ingestMany([]evOpt{o})[0]
}

func (e *env) ingestMany(os []evOpt) []int64 {
	e.t.Helper()
	var prepared []*et.PreparedEvent
	for _, o := range os {
		prepared = append(prepared, e.prepare(o))
	}
	if _, err := e.store.WriteEvents(context.Background(), prepared); err != nil {
		e.t.Fatal(err)
	}
	out := make([]int64, len(prepared))
	for i, p := range prepared {
		out[i] = e.int(`SELECT issue_id FROM events WHERE project_id = ? AND event_id = ?`, p.ProjectID, p.EventID[:])
	}
	return out
}

func (e *env) prepare(o evOpt) *et.PreparedEvent {
	e.t.Helper()
	e.n++
	if o.project == 0 {
		o.project = 1
	}
	if o.typ == "" {
		o.typ = "KeyError"
	}
	if o.fn == "" {
		o.fn = "add_item"
	}
	if o.file == "" {
		o.file = "shop/cart.py"
	}
	if o.at.IsZero() {
		o.at = t0
	}
	tags := map[string]string{"level": "error"}
	for k, v := range o.tags {
		tags[k] = v
	}
	id := fmt.Sprintf("%032x", e.n)
	frames := []any{map[string]any{"filename": o.file, "module": "shop.cart", "function": o.fn, "lineno": 42}}
	body := map[string]any{"event_id": id, "level": "error", "platform": "python",
		"exception": map[string]any{"values": []any{map[string]any{"type": o.typ, "value": "'sku-7'",
			"stacktrace": map[string]any{"frames": frames}}}}, "tags": tags}
	if o.url != "" {
		body["request"] = map[string]any{"url": o.url}
	}
	payload, _ := json.Marshal(body)
	item := &ingest.EventItem{
		UnitMeta: ingest.UnitMeta{ProjectID: o.project, KeyID: 1, Received: o.at},
		Record: ingest.EventRecord{EventID: id, Timestamp: o.at, Received: o.at, Level: "error", Platform: "python",
			Release: o.release, Handled: true, UserID: o.user, Tags: tags,
			Exception: &ingest.ExceptionInfo{Type: o.typ, Value: "'sku-7'"},
			Frame:     &ingest.FrameInfo{Filename: o.file, Module: "shop.cart", Function: o.fn}},
		Payload: payload,
	}
	p, err := et.Prepare(item)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) int(q string, args ...any) int64 {
	e.t.Helper()
	var v int64
	if err := e.d.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return v
}

func (e *env) str(q string, args ...any) string {
	e.t.Helper()
	var v string
	if err := e.d.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return v
}

// acts counts activity rows of an action on a target issue.
func (e *env) acts(action string, issue int64) int64 {
	e.t.Helper()
	return e.int(`SELECT count(*) FROM activity_log WHERE action = ? AND target_type = 'issue' AND target_id = ?`, action, issue)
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

func ctx() context.Context { return context.Background() }

func slogDiscard() *slog.Logger { return slog.New(slog.DiscardHandler) }
