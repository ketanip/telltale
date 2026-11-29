package projects

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/uptrace/bun"
	"path/filepath"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

func openDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

var ctx = context.Background()

func countActivity(t *testing.T, d *db.DB, action string) int {
	t.Helper()
	var n int
	if err := d.Read().QueryRowContext(ctx, `SELECT count(*) FROM activity_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreateProjectWritesKeyAndActivity(t *testing.T) {
	d := openDB(t)
	r := NewRepository(d, nil)
	actor := UserActor(7, "ketan", "ui")
	p, k, err := r.CreateProject(ctx, actor, "web-shop", "Web Shop", "javascript")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 || p.Slug != "web-shop" || p.Platform != "javascript" || len(p.AllowedOrigins) != 1 || p.AllowedOrigins[0] != "*" {
		t.Fatalf("project = %+v", p)
	}
	if len(k.PublicKey) != 32 || !k.Enabled || k.ProjectID != p.ID {
		t.Fatalf("key = %+v", k)
	}
	if countActivity(t, d, "project.create") != 1 || countActivity(t, d, "key.create") != 1 {
		t.Fatal("activity rows missing")
	}
	var name, via string
	var id int64
	if err := d.Read().QueryRowContext(ctx, `SELECT actor_name, via, actor_id FROM activity_log WHERE action='project.create'`).Scan(&name, &via, &id); err != nil || name != "ketan" || via != "ui" || id != 7 {
		t.Fatalf("activity actor = %q %q %d %v", name, via, id, err)
	}
	if _, _, err := r.CreateProject(ctx, actor, "web-shop", "Dup", ""); !errors.Is(err, ErrSlugTaken) {
		t.Fatalf("dup err = %v", err)
	}
	if _, _, err := r.CreateProject(ctx, actor, "Bad Slug", "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid err = %v", err)
	}
	if _, _, err := r.CreateProject(ctx, Actor{}, "ok", "x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("actor err = %v", err)
	}
	// failed creates left nothing behind
	if got, _ := r.ListProjects(ctx); len(got) != 1 {
		t.Fatalf("projects = %d", len(got))
	}
}

func TestActivityRollsBackWithChange(t *testing.T) {
	d := openDB(t)
	r := NewRepository(d, nil)
	// Valid Actor but a missing project: the update fails, so no activity row may remain.
	if err := r.SetAllowedOrigins(ctx, SystemActor("job"), 999, []string{"https://a.example"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if countActivity(t, d, "project.update_origins") != 0 {
		t.Fatal("activity row written for failed change")
	}
}

func TestSettingsAndKeyLifecycle(t *testing.T) {
	d := openDB(t)
	r := NewRepository(d, nil)
	a := SystemActor("test")
	p, k1, _ := r.CreateProject(ctx, a, "api", "API", "")
	if err := r.SetAllowedOrigins(ctx, a, p.ID, []string{"https://a.example"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetInboundFilters(ctx, a, p.ID, json.RawMessage(`{"localhost":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.SetInboundFilters(ctx, a, p.ID, json.RawMessage(`[1]`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	got, err := r.GetProject(ctx, p.ID)
	if err != nil || got.AllowedOrigins[0] != "https://a.example" || string(got.InboundFilters) != `{"localhost":true}` {
		t.Fatalf("got %+v %v", got, err)
	}
	if bySlug, err := r.GetProjectBySlug(ctx, "api"); err != nil || bySlug.ID != p.ID {
		t.Fatal("by slug")
	}
	k2, err := r.CreateKey(ctx, a, p.ID, "CI")
	if err != nil || k2.Label != "CI" || k2.PublicKey == k1.PublicKey {
		t.Fatalf("k2 %+v %v", k2, err)
	}
	k3, err := r.RotateKey(ctx, a, k1.ID)
	if err != nil || k3.PublicKey == k1.PublicKey || !k3.Enabled {
		t.Fatalf("k3 %+v %v", k3, err)
	}
	old, _ := r.GetKey(ctx, k1.ID)
	if old.Enabled {
		t.Fatal("rotated key still enabled")
	}
	if err := r.DisableKey(ctx, a, k2.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.DisableKey(ctx, a, 12345); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	keys, _ := r.ListKeys(ctx, p.ID)
	if len(keys) != 3 {
		t.Fatalf("keys = %d", len(keys))
	}
	if err := r.SetDisabled(ctx, a, p.ID, true); err != nil {
		t.Fatal(err)
	}
	got, _ = r.GetProject(ctx, p.ID)
	if got.DisabledAt == nil {
		t.Fatal("not disabled")
	}
	for _, act := range []string{"project.update_origins", "project.update_filters", "key.rotate", "key.disable", "project.disable"} {
		if countActivity(t, d, act) != 1 {
			t.Errorf("activity %s count != 1", act)
		}
	}
}

func TestResolverCacheInvalidationAndNegative(t *testing.T) {
	d := openDB(t)
	clk := clock.NewFake(time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC))
	repo := NewRepository(d, clk)
	res := NewKeyResolver(d, ResolverOptions{Clock: clk})
	repo.OnChange(res.InvalidateProject)
	a := SystemActor("test")

	unknown := "0123456789abcdef0123456789abcdef"
	if _, err := res.ResolveKey(ctx, unknown); !errors.Is(err, ingest.ErrKeyNotFound) {
		t.Fatalf("err = %v", err)
	}
	p, k, _ := repo.CreateProject(ctx, a, "web", "Web", "")
	// Creating a project invalidates negatives, so the new key resolves immediately.
	info, err := res.ResolveKey(ctx, k.PublicKey)
	if err != nil || info.ProjectID != p.ID || info.KeyID != k.ID || !info.KeyEnabled || !info.ProjectEnabled || info.DailyCap != nil || !info.SpikeSampling {
		t.Fatalf("info = %+v %v", info, err)
	}

	// Cached: a change behind the repository's back (raw SQL) is not seen until TTL expiry.
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE project_keys SET is_enabled = 0 WHERE id = ?`, k.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if info, _ = res.ResolveKey(ctx, k.PublicKey); !info.KeyEnabled {
		t.Fatal("expected cached enabled")
	}
	clk.Advance(DefaultTTL + time.Second)
	if info, _ = res.ResolveKey(ctx, k.PublicKey); info.KeyEnabled {
		t.Fatal("expected refreshed after TTL")
	}

	// Explicit invalidation through the repository.
	k2, _ := repo.CreateKey(ctx, a, p.ID, "x")
	if i, _ := res.ResolveKey(ctx, k2.PublicKey); !i.KeyEnabled {
		t.Fatal("k2")
	}
	if err := repo.DisableKey(ctx, a, k2.ID); err != nil {
		t.Fatal(err)
	}
	if i, _ := res.ResolveKey(ctx, k2.PublicKey); i.KeyEnabled {
		t.Fatal("disable not visible after invalidation")
	}

	// Origins and project disable.
	if o, found, err := res.ProjectOrigins(ctx, p.ID); err != nil || !found || o[0] != "*" {
		t.Fatalf("origins %v %v %v", o, found, err)
	}
	_ = repo.SetAllowedOrigins(ctx, a, p.ID, []string{"https://x.example"})
	if o, _, _ := res.ProjectOrigins(ctx, p.ID); o[0] != "https://x.example" {
		t.Fatalf("origins not invalidated: %v", o)
	}
	if _, found, _ := res.ProjectOrigins(ctx, 4242); found {
		t.Fatal("unknown project found")
	}
	_ = repo.SetDisabled(ctx, a, p.ID, true)
	if i, _ := res.ResolveKey(ctx, k2.PublicKey); i.ProjectEnabled {
		t.Fatal("project still enabled")
	}

	// Negative cache: expires after NegativeTTL.
	if _, err := res.ResolveKey(ctx, unknown); !errors.Is(err, ingest.ErrKeyNotFound) {
		t.Fatal("unknown")
	}
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO project_keys (project_id, public_key, created_at, updated_at) VALUES (?, ?, 0, 0)`, p.ID, unknown)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := res.ResolveKey(ctx, unknown); !errors.Is(err, ingest.ErrKeyNotFound) {
		t.Fatal("negative entry should still be cached")
	}
	clk.Advance(DefaultNegativeTTL + time.Second)
	if _, err := res.ResolveKey(ctx, unknown); err != nil {
		t.Fatalf("after negative TTL: %v", err)
	}
}
