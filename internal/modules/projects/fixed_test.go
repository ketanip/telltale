package projects

import (
	"errors"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

func TestPutFixedProjectCreatesAndResets(t *testing.T) {
	d := openDB(t)
	r := NewRepository(d, nil)
	res := NewKeyResolver(d, ResolverOptions{})
	r.OnChange(res.InvalidateProject)
	actor := SystemActor("conformance")
	const key = "0a1b2c3d4e5f60718293a4b5c6d7e8f9"

	if err := r.PutFixedProject(ctx, actor, FixedProject{ID: 7, Keys: []FixedKey{{PublicKey: key, Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	info, err := res.ResolveKey(ctx, key)
	if err != nil || info.ProjectID != 7 || !info.KeyEnabled || !info.ProjectEnabled || info.SpikeSampling ||
		info.DailyCap == nil || *info.DailyCap != 0 || len(info.AllowedOrigins) != 1 || info.AllowedOrigins[0] != "*" {
		t.Fatalf("after create: %+v, %v", info, err)
	}

	// Reset: key disabled, origins changed, the earlier state does not leak through the cache.
	if err := r.PutFixedProject(ctx, actor, FixedProject{ID: 7, AllowedOrigins: []string{"127.0.0.1"},
		Keys: []FixedKey{{PublicKey: key}}}); err != nil {
		t.Fatal(err)
	}
	info, err = res.ResolveKey(ctx, key)
	if err != nil || info.KeyEnabled || len(info.AllowedOrigins) != 1 || info.AllowedOrigins[0] != "127.0.0.1" {
		t.Fatalf("after reset: %+v, %v", info, err)
	}

	// Unknown: the public key stops resolving; the row stays (keys are never deleted).
	if err := r.PutFixedProject(ctx, actor, FixedProject{ID: 7, UnknownKeys: []string{key}}); err != nil {
		t.Fatal(err)
	}
	res.InvalidateAll()
	if _, err := res.ResolveKey(ctx, key); !errors.Is(err, ingest.ErrKeyNotFound) {
		t.Fatalf("unknown key resolved: %v", err)
	}
	keys, err := r.ListKeys(ctx, 7)
	if err != nil || len(keys) != 1 || keys[0].Enabled || keys[0].PublicKey == key {
		t.Fatalf("keys = %+v, %v", keys, err)
	}
	if n := countActivity(t, d, "project.reset_fixed"); n != 3 {
		t.Fatalf("activity rows = %d, want 3", n)
	}

	if err := r.PutFixedProject(ctx, actor, FixedProject{ID: 7, Keys: []FixedKey{{PublicKey: "XYZ"}}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad key: %v", err)
	}
}
