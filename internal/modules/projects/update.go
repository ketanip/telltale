package projects

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/uptrace/bun"
)

// ProjectUpdate changes a project's name, platform or daily event cap; nil fields stay. ClearDailyCap removes
// the cap (DailyCap is then ignored).
type ProjectUpdate struct {
	Name          *string
	Platform      *string
	DailyCap      *int64 // events per day, >= 0
	ClearDailyCap bool
}

// UpdateProject applies u in one transaction with one project.update entry listing each changed field with
// its old and new value. A change to nothing writes no entry.
func (r *Repository) UpdateProject(ctx context.Context, actor Actor, id int64, u ProjectUpdate) (Project, error) {
	if err := actor.Validate(); err != nil {
		return Project{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if u.Name != nil && (len(*u.Name) < 1 || len(*u.Name) > 100) {
		return Project{}, fmt.Errorf("%w: name must be 1-100 characters", ErrInvalid)
	}
	if u.Platform != nil && (len(*u.Platform) < 1 || len(*u.Platform) > 64) {
		return Project{}, fmt.Errorf("%w: platform must be 1-64 characters", ErrInvalid)
	}
	if u.DailyCap != nil && *u.DailyCap < 0 {
		return Project{}, fmt.Errorf("%w: daily cap must be zero or more", ErrInvalid)
	}
	var p Project
	changed := false
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		old, err := getProject(ctx, tx, id)
		if err != nil {
			return err
		}
		p = old
		diff := map[string]any{}
		if u.Name != nil && *u.Name != old.Name {
			diff["name"] = map[string]any{"old": old.Name, "new": *u.Name}
			p.Name = *u.Name
		}
		if u.Platform != nil && *u.Platform != old.Platform {
			diff["platform"] = map[string]any{"old": old.Platform, "new": *u.Platform}
			p.Platform = *u.Platform
		}
		switch {
		case u.ClearDailyCap && old.DailyCap != nil:
			diff["daily_cap"] = map[string]any{"old": *old.DailyCap, "new": nil}
			p.DailyCap = nil
		case !u.ClearDailyCap && u.DailyCap != nil && (old.DailyCap == nil || *old.DailyCap != *u.DailyCap):
			diff["daily_cap"] = map[string]any{"old": old.DailyCap, "new": *u.DailyCap}
			v := *u.DailyCap
			p.DailyCap = &v
		}
		if len(diff) == 0 {
			return nil
		}
		changed = true
		now := ms(r.clock.Now())
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET name = ?, platform = ?, daily_cap = ?, updated_at = ? WHERE id = ?`,
			p.Name, p.Platform, p.DailyCap, now, id); err != nil {
			return err
		}
		if err := r.logActivity(ctx, tx, actor, "project.update", "project", id, id, map[string]any{"changes": diff}); err != nil {
			return err
		}
		p, err = getProject(ctx, tx, id)
		return err
	})
	if err != nil {
		return Project{}, err
	}
	if changed {
		r.changed(id)
	}
	return p, nil
}

// CreateProjectWithFilters is CreateProject that also stores the project's initial inbound filter settings
// (a JSON object, e.g. the filters' defaults) in the same transaction. filters nil or empty keeps the
// column default.
func (r *Repository) CreateProjectWithFilters(ctx context.Context, actor Actor, slug, name, platform string, filters json.RawMessage) (Project, Key, error) {
	if len(filters) == 0 {
		return r.CreateProject(ctx, actor, slug, name, platform)
	}
	var obj map[string]any
	if err := json.Unmarshal(filters, &obj); err != nil || obj == nil {
		return Project{}, Key{}, fmt.Errorf("%w: filters must be a JSON object", ErrInvalid)
	}
	return r.createProject(ctx, actor, slug, name, platform, string(filters))
}
