package monitors_test

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/monitors"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// 2026-11-29 10:15 UTC, a Sunday.
var t0 = time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)

var alice = activity.UserActor(1, "alice", activity.ViaUI)

func ctx() context.Context { return context.Background() }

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

func (p *pubRec) names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, e := range p.evs {
		out = append(out, e.EventName())
	}
	return out
}

func (p *pubRec) last() eventbus.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.evs) == 0 {
		return nil
	}
	return p.evs[len(p.evs)-1]
}

type rejRec struct {
	mu      sync.Mutex
	reasons []string
}

func (r *rejRec) CheckInRejected(_ context.Context, _ ingest.UnitMeta, slug, reason string) {
	r.mu.Lock()
	r.reasons = append(r.reasons, slug+":"+reason)
	r.mu.Unlock()
}

type env struct {
	t   *testing.T
	d   *db.DB
	clk *clock.Fake
	pub *pubRec
	rej *rejRec
	svc *monitors.Service
}

func newEnv(t *testing.T, o monitors.Options) *env {
	t.Helper()
	d, err := db.Open(ctx(), filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx()); err != nil {
		t.Fatal(err)
	}
	now := t0.UnixMilli()
	if err := d.Write(ctx(), func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('ops-cron', 'Ops cron', ?, ?)`, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, d: d, clk: clock.NewFake(t0), pub: &pubRec{}, rej: &rejRec{}}
	e.svc = monitors.New(monitors.Deps{DB: d, Clock: e.clk, Publisher: e.pub, Rejects: e.rej,
		Logger: slog.New(slog.DiscardHandler)}, o)
	return e
}

func (e *env) int(q string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.d.Read().QueryRowContext(ctx(), q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (e *env) str(q string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.d.Read().QueryRowContext(ctx(), q, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return s
}

func (e *env) monitor(slug string) *monitors.Monitor {
	e.t.Helper()
	m, err := e.svc.GetBySlug(ctx(), 1, slug)
	if err != nil {
		e.t.Fatalf("monitor %s: %v", slug, err)
	}
	return m
}

type ci struct {
	n        int
	slug     string
	status   string
	duration *float64
	config   *ingest.MonitorConfig
}

func (e *env) checkIns(cs ...ci) {
	e.t.Helper()
	var units []ingest.WorkUnit
	for i, c := range cs {
		units = append(units, &ingest.CheckInItem{
			UnitMeta: ingest.UnitMeta{ProjectID: 1, KeyID: 1, Received: e.clk.Now(), ItemIndex: i},
			Record: ingest.CheckInRecord{CheckInID: fmt.Sprintf("%032x", c.n+1), MonitorSlug: c.slug, Status: c.status,
				Duration: c.duration, Config: c.config},
		})
	}
	if err := e.svc.CheckIns().HandleUnits(ctx(), units); err != nil {
		e.t.Fatal(err)
	}
}

func i64(v int64) *int64 { return &v }
