package projects

import (
	"encoding/json"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest/filters"
)

func TestResolverCompilesInboundFilters(t *testing.T) {
	d := openDB(t)
	r := NewRepository(d, nil)
	res := NewKeyResolver(d, ResolverOptions{})
	r.OnChange(res.InvalidateProject)
	a := SystemActor("test")
	p, k, err := r.CreateProject(ctx, a, "web-shop", "Web shop", "javascript")
	if err != nil {
		t.Fatal(err)
	}
	const hash = "0123456789abcdef0123456789abcdef"

	info, err := res.ResolveKey(ctx, k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := info.FilterConfig.(*filters.Compiled); !ok {
		t.Fatalf("FilterConfig is %T, want *filters.Compiled", info.FilterConfig)
	}
	if c, _ := res.ProjectFilters(ctx, p.ID); c == nil || filters.DiscardsHash(c, hash) {
		t.Fatalf("fresh project: compiled %v, discards %v", c, filters.DiscardsHash(c, hash))
	}

	if err := r.SetInboundFilters(ctx, a, p.ID, json.RawMessage(`{"discarded_hashes":["`+hash+`"]}`)); err != nil {
		t.Fatal(err)
	}
	c, err := res.ProjectFilters(ctx, p.ID)
	if err != nil || !filters.DiscardsHash(c, hash) {
		t.Fatalf("after change: err %v, discards %v (cache not invalidated?)", err, filters.DiscardsHash(c, hash))
	}
	info, _ = res.ResolveKey(ctx, k.PublicKey)
	if !filters.DiscardsHash(info.FilterConfig, hash) {
		t.Fatal("key entry does not carry the new filters")
	}
	if c, err := res.ProjectFilters(ctx, 9999); c != nil || err != nil {
		t.Fatalf("unknown project: %v %v", c, err)
	}
}
