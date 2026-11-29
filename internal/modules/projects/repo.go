package projects

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ketanip/telltale/internal/platform/activity"
	"strings"
	"sync/atomic"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

// Errors returned by the repository.
var (
	ErrNotFound  = errors.New("projects: not found")
	ErrSlugTaken = errors.New("projects: slug already in use")
	ErrInvalid   = errors.New("projects: invalid input")
)

// Project is a row of projects (the columns the management API needs now).
type Project struct {
	ID             int64
	Slug           string
	Name           string
	Platform       string
	AllowedOrigins []string
	InboundFilters json.RawMessage // JSON object, owned by the inbound filters
	DailyCap       *int64
	SpikeSampling  bool
	DisabledAt     *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Key is a row of project_keys.
type Key struct {
	ID              int64
	ProjectID       int64
	PublicKey       string
	Label           string
	Enabled         bool
	RateLimitCount  *int64
	RateLimitWindow *time.Duration
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Repository reads and writes projects and DSN keys. Every write goes through db.Write and adds its
// activity_log row in the same transaction (D18).
type Repository struct {
	db    *db.DB
	clock clock.Clock
	hook  atomic.Pointer[func(projectID int64)]
}

// NewRepository returns a repository on d. clk nil means the system clock.
func NewRepository(d *db.DB, clk clock.Clock) *Repository {
	if clk == nil {
		clk = clock.System{}
	}
	return &Repository{db: d, clock: clk}
}

// OnChange registers fn, called after every committed change to a project or one of its keys (the
// project id; 0 never). Wiring points it at KeyResolver.InvalidateProject.
func (r *Repository) OnChange(fn func(projectID int64)) { r.hook.Store(&fn) }

func (r *Repository) changed(projectID int64) {
	if fn := r.hook.Load(); fn != nil {
		(*fn)(projectID)
	}
}

func ms(t time.Time) int64 { return t.UnixMilli() }

// newPublicKey returns 32 random lowercase hex characters.
func newPublicKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidSlug reports whether s satisfies the projects.slug CHECK.
func ValidSlug(s string) bool {
	if len(s) < 1 || len(s) > 50 || strings.HasPrefix(s, "-") || strings.HasSuffix(s, "-") {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// logActivity inserts one activity_log row inside tx (package activity, D18).
func (r *Repository) logActivity(ctx context.Context, tx bun.IDB, a Actor, action, targetType string, targetID, projectID int64, details map[string]any) error {
	return activity.Record(ctx, tx, r.clock.Now(), a, activity.Entry{
		Action: action, TargetType: targetType, TargetID: targetID, ProjectID: projectID, Details: details,
	})
}

// ---- projects ---------------------------------------------------------------------------------------

// CreateProject inserts a project and its first (default) key in one transaction, with activity rows
// project.create and key.create. platform "" means "other".
func (r *Repository) CreateProject(ctx context.Context, actor Actor, slug, name, platform string) (Project, Key, error) {
	return r.createProject(ctx, actor, slug, name, platform, "")
}

// createProject is CreateProject; filters "" keeps the inbound_filters column default.
func (r *Repository) createProject(ctx context.Context, actor Actor, slug, name, platform, filters string) (Project, Key, error) {
	if err := actor.Validate(); err != nil {
		return Project{}, Key{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if platform == "" {
		platform = "other"
	}
	if !ValidSlug(slug) || len(name) < 1 || len(name) > 100 || len(platform) > 64 {
		return Project{}, Key{}, fmt.Errorf("%w: slug, name or platform", ErrInvalid)
	}
	var p Project
	var k Key
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := ms(r.clock.Now())
		q, args := `INSERT INTO projects (slug, name, platform, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{slug, name, platform, now, now}
		if filters != "" {
			q = `INSERT INTO projects (slug, name, platform, created_at, updated_at, inbound_filters) VALUES (?, ?, ?, ?, ?, ?)`
			args = append(args, filters)
		}
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			if isUnique(err) {
				return ErrSlugTaken
			}
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if k, err = r.insertKey(ctx, tx, id, "Default", now); err != nil {
			return err
		}
		if err := r.logActivity(ctx, tx, actor, "project.create", "project", id, id,
			map[string]any{"slug": slug, "name": name, "platform": platform}); err != nil {
			return err
		}
		if err := r.logActivity(ctx, tx, actor, "key.create", "project_key", k.ID, id, map[string]any{"label": k.Label}); err != nil {
			return err
		}
		p, err = getProject(ctx, tx, id)
		return err
	})
	if err != nil {
		return Project{}, Key{}, err
	}
	r.changed(p.ID)
	return p, k, nil
}

// GetProject returns one project, or ErrNotFound.
func (r *Repository) GetProject(ctx context.Context, id int64) (Project, error) {
	return getProject(ctx, r.db.Read(), id)
}

// GetProjectBySlug returns one project, or ErrNotFound.
func (r *Repository) GetProjectBySlug(ctx context.Context, slug string) (Project, error) {
	return scanProject(r.db.Read().QueryRowContext(ctx, projectSelect+` WHERE slug = ?`, slug))
}

// ListProjects returns all projects ordered by id.
func (r *Repository) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := r.db.Read().QueryContext(ctx, projectSelect+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetAllowedOrigins replaces the project's CORS origins. An empty list is stored as ["*"].
func (r *Repository) SetAllowedOrigins(ctx context.Context, actor Actor, projectID int64, origins []string) error {
	if len(origins) == 0 {
		origins = []string{"*"}
	}
	for _, o := range origins {
		if o == "" {
			return fmt.Errorf("%w: empty origin", ErrInvalid)
		}
	}
	j, _ := json.Marshal(origins)
	return r.updateProject(ctx, actor, projectID, "project.update_origins", "allowed_origins", string(j), map[string]any{"allowed_origins": origins})
}

// SetInboundFilters replaces the project's inbound filter settings (a JSON object, owned by the filters).
func (r *Repository) SetInboundFilters(ctx context.Context, actor Actor, projectID int64, filters json.RawMessage) error {
	var obj map[string]any
	if err := json.Unmarshal(filters, &obj); err != nil || obj == nil {
		return fmt.Errorf("%w: filters must be a JSON object", ErrInvalid)
	}
	return r.updateProject(ctx, actor, projectID, "project.update_filters", "inbound_filters", string(filters), map[string]any{"inbound_filters": obj})
}

// SetDisabled disables (true) or re-enables (false) a project. A disabled project stops accepting events.
func (r *Repository) SetDisabled(ctx context.Context, actor Actor, projectID int64, disabled bool) error {
	if err := actor.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	action := "project.enable"
	var val any
	if disabled {
		action, val = "project.disable", ms(r.clock.Now())
	}
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE projects SET disabled_at = ?, updated_at = ? WHERE id = ?`, val, ms(r.clock.Now()), projectID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return r.logActivity(ctx, tx, actor, action, "project", projectID, projectID, nil)
	})
	if err == nil {
		r.changed(projectID)
	}
	return err
}

func (r *Repository) updateProject(ctx context.Context, actor Actor, id int64, action, column, value string, details map[string]any) error {
	if err := actor.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		// column is a package constant, never caller input.
		res, err := tx.ExecContext(ctx, `UPDATE projects SET `+column+` = ?, updated_at = ? WHERE id = ?`, value, ms(r.clock.Now()), id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return r.logActivity(ctx, tx, actor, action, "project", id, id, details)
	})
	if err == nil {
		r.changed(id)
	}
	return err
}

const projectSelect = `SELECT id, slug, name, platform, allowed_origins, inbound_filters, daily_cap, spike_sampling,
	disabled_at, created_at, updated_at FROM projects`

type scanner interface{ Scan(dest ...any) error }

func scanProject(s scanner) (Project, error) {
	var p Project
	var origins, filters string
	var cap, disabled sql.NullInt64
	var spike int
	var created, updated int64
	if err := s.Scan(&p.ID, &p.Slug, &p.Name, &p.Platform, &origins, &filters, &cap, &spike, &disabled, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Project{}, ErrNotFound
		}
		return Project{}, err
	}
	if err := json.Unmarshal([]byte(origins), &p.AllowedOrigins); err != nil {
		return Project{}, fmt.Errorf("projects: allowed_origins of %d: %w", p.ID, err)
	}
	p.InboundFilters = json.RawMessage(filters)
	if cap.Valid {
		p.DailyCap = &cap.Int64
	}
	p.SpikeSampling = spike == 1
	if disabled.Valid {
		t := time.UnixMilli(disabled.Int64).UTC()
		p.DisabledAt = &t
	}
	p.CreatedAt, p.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return p, nil
}

func getProject(ctx context.Context, q bun.IDB, id int64) (Project, error) {
	return scanProject(q.QueryRowContext(ctx, projectSelect+` WHERE id = ?`, id))
}

// ---- keys -------------------------------------------------------------------------------------------

const keySelect = `SELECT id, project_id, public_key, label, is_enabled, rate_limit_count, rate_limit_window_seconds,
	created_at, updated_at FROM project_keys`

func scanKey(s scanner) (Key, error) {
	var k Key
	var en int
	var cnt, win sql.NullInt64
	var created, updated int64
	if err := s.Scan(&k.ID, &k.ProjectID, &k.PublicKey, &k.Label, &en, &cnt, &win, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Key{}, ErrNotFound
		}
		return Key{}, err
	}
	k.Enabled = en == 1
	if cnt.Valid {
		k.RateLimitCount = &cnt.Int64
		w := time.Duration(win.Int64) * time.Second
		k.RateLimitWindow = &w
	}
	k.CreatedAt, k.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return k, nil
}

// ListKeys returns a project's keys, oldest first.
func (r *Repository) ListKeys(ctx context.Context, projectID int64) ([]Key, error) {
	rows, err := r.db.Read().QueryContext(ctx, keySelect+` WHERE project_id = ? ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Key
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// GetKey returns one key, or ErrNotFound.
func (r *Repository) GetKey(ctx context.Context, keyID int64) (Key, error) {
	return scanKey(r.db.Read().QueryRowContext(ctx, keySelect+` WHERE id = ?`, keyID))
}

func (r *Repository) insertKey(ctx context.Context, tx bun.IDB, projectID int64, label string, now int64) (Key, error) {
	pub, err := newPublicKey()
	if err != nil {
		return Key{}, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO project_keys (project_id, public_key, label, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		projectID, pub, label, now, now)
	if err != nil {
		return Key{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Key{}, err
	}
	return scanKey(tx.QueryRowContext(ctx, keySelect+` WHERE id = ?`, id))
}

// CreateKey adds an enabled key with a fresh random public key to a project.
func (r *Repository) CreateKey(ctx context.Context, actor Actor, projectID int64, label string) (Key, error) {
	if err := actor.Validate(); err != nil {
		return Key{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if label == "" {
		label = "Default"
	}
	if len(label) > 100 {
		return Key{}, fmt.Errorf("%w: label too long", ErrInvalid)
	}
	var k Key
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if _, err := getProject(ctx, tx, projectID); err != nil {
			return err
		}
		var err error
		if k, err = r.insertKey(ctx, tx, projectID, label, ms(r.clock.Now())); err != nil {
			return err
		}
		return r.logActivity(ctx, tx, actor, "key.create", "project_key", k.ID, projectID, map[string]any{"label": label})
	})
	if err == nil {
		r.changed(projectID)
	}
	return k, err
}

// DisableKey disables a key (keys are never deleted, so usage rows keep pointing at them).
func (r *Repository) DisableKey(ctx context.Context, actor Actor, keyID int64) error {
	if err := actor.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var projectID int64
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var err error
		if projectID, err = disableKey(ctx, tx, keyID, ms(r.clock.Now())); err != nil {
			return err
		}
		return r.logActivity(ctx, tx, actor, "key.disable", "project_key", keyID, projectID, nil)
	})
	if err == nil {
		r.changed(projectID)
	}
	return err
}

func disableKey(ctx context.Context, tx bun.IDB, keyID, now int64) (int64, error) {
	var projectID int64
	if err := tx.QueryRowContext(ctx, `SELECT project_id FROM project_keys WHERE id = ?`, keyID).Scan(&projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	_, err := tx.ExecContext(ctx, `UPDATE project_keys SET is_enabled = 0, updated_at = ? WHERE id = ?`, now, keyID)
	return projectID, err
}

// RotateKey creates a new key (same label and per-key rate limit, new random public key) and disables the
// old one, in one transaction. It returns the new key.
func (r *Repository) RotateKey(ctx context.Context, actor Actor, keyID int64) (Key, error) {
	if err := actor.Validate(); err != nil {
		return Key{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var nk Key
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		old, err := scanKey(tx.QueryRowContext(ctx, keySelect+` WHERE id = ?`, keyID))
		if err != nil {
			return err
		}
		now := ms(r.clock.Now())
		if nk, err = r.insertKey(ctx, tx, old.ProjectID, old.Label, now); err != nil {
			return err
		}
		if old.RateLimitCount != nil {
			if _, err = tx.ExecContext(ctx, `UPDATE project_keys SET rate_limit_count = ?, rate_limit_window_seconds = ? WHERE id = ?`,
				*old.RateLimitCount, int64(*old.RateLimitWindow/time.Second), nk.ID); err != nil {
				return err
			}
			nk.RateLimitCount, nk.RateLimitWindow = old.RateLimitCount, old.RateLimitWindow
		}
		if _, err = disableKey(ctx, tx, keyID, now); err != nil {
			return err
		}
		return r.logActivity(ctx, tx, actor, "key.rotate", "project_key", keyID, old.ProjectID,
			map[string]any{"old_key_id": keyID, "new_key_id": nk.ID})
	})
	if err == nil {
		r.changed(nk.ProjectID)
	}
	return nk, err
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
