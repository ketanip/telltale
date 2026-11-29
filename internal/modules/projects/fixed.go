package projects

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/uptrace/bun"
)

// FixedKey is a DSN key with a caller-chosen public key.
type FixedKey struct {
	PublicKey string // 32 lowercase hex
	Enabled   bool
}

// FixedProject describes a project whose id and DSN keys are chosen by the caller rather than allocated.
// Only test tooling uses it: the live SDK conformance suite (internal/modules/ops/conformance), whose
// recorded SDK traffic carries a fixed DSN (project id and public key).
type FixedProject struct {
	ID             int64
	AllowedOrigins []string
	// Keys are created (or moved to this project) with the given state.
	Keys []FixedKey
	// UnknownKeys must not resolve afterwards: an existing key row with one of these public keys gets a
	// fresh random public key and is disabled (keys are never deleted).
	UnknownKeys []string
}

// PutFixedProject creates the project with exactly fp.ID, or resets it if it exists, to a plain state:
// enabled, the given allowed origins, no inbound filters, no extra scrubbing rules, no daily cap (0), spike
// sampling off, and exactly fp.Keys enabled as given (no per-key rate limits); every other key of the
// project is disabled. One transaction with one activity row (project.reset_fixed).
func (r *Repository) PutFixedProject(ctx context.Context, actor Actor, fp FixedProject) error {
	if err := actor.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if fp.ID <= 0 {
		return fmt.Errorf("%w: project id must be positive", ErrInvalid)
	}
	origins := fp.AllowedOrigins
	if origins == nil {
		origins = []string{"*"}
	}
	originsJSON, err := json.Marshal(origins)
	if err != nil {
		return err
	}
	for _, k := range append(append([]string(nil), keyStrings(fp.Keys)...), fp.UnknownKeys...) {
		if !validPublicKey(k) {
			return fmt.Errorf("%w: public key %q must be 32 lowercase hex characters", ErrInvalid, k)
		}
	}
	err = r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := ms(r.clock.Now())
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM projects WHERE id = ?`, fp.ID).Scan(&exists)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			slug := fmt.Sprintf("fixed-%d", fp.ID)
			if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, slug, name, platform, created_at, updated_at)
				VALUES (?, ?, ?, 'other', ?, ?)`, fp.ID, slug, slug, now, now); err != nil {
				if isUnique(err) {
					return ErrSlugTaken
				}
				return err
			}
		case err != nil:
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET allowed_origins = ?, inbound_filters = '{}',
				scrubbing_rules = '{}', daily_cap = 0, spike_sampling = 0, disabled_at = NULL, updated_at = ?
			WHERE id = ?`, string(originsJSON), now, fp.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_keys SET is_enabled = 0, updated_at = ? WHERE project_id = ?`,
			now, fp.ID); err != nil {
			return err
		}
		for _, k := range fp.UnknownKeys {
			fresh, err := newPublicKey()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE project_keys SET public_key = ?, is_enabled = 0, updated_at = ?
				WHERE public_key = ?`, fresh, now, k); err != nil {
				return err
			}
		}
		for _, k := range fp.Keys {
			en := 0
			if k.Enabled {
				en = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO project_keys (project_id, public_key, label, is_enabled,
					created_at, updated_at) VALUES (?, ?, 'Fixed', ?, ?, ?)
				ON CONFLICT (public_key) DO UPDATE SET project_id = excluded.project_id, is_enabled = excluded.is_enabled,
					rate_limit_count = NULL, rate_limit_window_seconds = NULL, updated_at = excluded.updated_at`,
				fp.ID, k.PublicKey, en, now, now); err != nil {
				return err
			}
		}
		return r.logActivity(ctx, tx, actor, "project.reset_fixed", "project", fp.ID, fp.ID,
			map[string]any{"keys": len(fp.Keys), "allowed_origins": origins})
	})
	if err != nil {
		return err
	}
	r.changed(fp.ID)
	return nil
}

func keyStrings(keys []FixedKey) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k.PublicKey
	}
	return out
}

func validPublicKey(k string) bool {
	if len(k) != 32 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
