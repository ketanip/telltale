package projects

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestUpdateProjectAndCreateWithFilters(t *testing.T) {
	d := openDB(t)
	r := NewRepository(d, nil)
	actor := UserActor(7, "ketan", "ui")
	var changed []int64
	r.OnChange(func(id int64) { changed = append(changed, id) })

	p, _, err := r.CreateProjectWithFilters(ctx, actor, "web-shop", "Web shop", "python", json.RawMessage(`{"web_crawlers":true}`))
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(p.InboundFilters, &f); err != nil || f["web_crawlers"] != true {
		t.Fatalf("filters = %s", p.InboundFilters)
	}
	if _, _, err := r.CreateProjectWithFilters(ctx, actor, "x", "x", "", json.RawMessage(`[]`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("array filters err = %v", err)
	}

	name, cap := "Shop", int64(5000)
	got, err := r.UpdateProject(ctx, actor, p.ID, ProjectUpdate{Name: &name, DailyCap: &cap})
	if err != nil || got.Name != "Shop" || got.DailyCap == nil || *got.DailyCap != 5000 || got.Platform != "python" {
		t.Fatalf("update = %+v %v", got, err)
	}
	if n := countActivity(t, d, "project.update"); n != 1 {
		t.Fatalf("project.update entries = %d", n)
	}
	// No change: no entry.
	if _, err := r.UpdateProject(ctx, actor, p.ID, ProjectUpdate{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if n := countActivity(t, d, "project.update"); n != 1 {
		t.Fatalf("no-op wrote an entry: %d", n)
	}
	got, err = r.UpdateProject(ctx, actor, p.ID, ProjectUpdate{ClearDailyCap: true})
	if err != nil || got.DailyCap != nil {
		t.Fatalf("clear cap = %+v %v", got, err)
	}
	empty := ""
	if _, err := r.UpdateProject(ctx, actor, p.ID, ProjectUpdate{Name: &empty}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name err = %v", err)
	}
	if _, err := r.UpdateProject(ctx, actor, 999, ProjectUpdate{Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project err = %v", err)
	}
	if len(changed) != 3 { // create, update, clear
		t.Fatalf("change hooks = %v", changed)
	}
}
