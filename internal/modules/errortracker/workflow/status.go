package workflow

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Resolution kinds (issues.resolution).
const (
	ResolveNow           = "now"
	ResolveInRelease     = "in_release"
	ResolveInNextRelease = "in_next_release"
)

// Resolution says how an issue is resolved. Release is the version for ResolveInRelease (created if
// Telltale has not seen it yet, so "fixed in 1.4.3" can be set before the deploy).
type Resolution struct {
	Kind    string
	Release string
}

func (r Resolution) validate() error {
	switch r.Kind {
	case ResolveNow, ResolveInNextRelease:
		if r.Release != "" {
			return fmt.Errorf("%w: release only goes with %s", ErrInvalid, ResolveInRelease)
		}
	case ResolveInRelease:
		if n := len(strings.TrimSpace(r.Release)); n < 1 || len(r.Release) > 200 {
			return fmt.Errorf("%w: release version must be 1-200 characters", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: unknown resolution %q", ErrInvalid, r.Kind)
	}
	return nil
}

const clearSnooze = `ignore_until = NULL, ignore_until_times_seen = NULL, ignore_until_user_count = NULL`

// Resolve resolves one issue; false means it already was resolved that way (no entry written).
func (s *Service) Resolve(ctx context.Context, actor activity.Actor, issueID int64, r Resolution) (bool, error) {
	res, err := s.BulkResolve(ctx, actor, []int64{issueID}, r)
	return len(res.Changed) == 1, err
}

// BulkResolve resolves many issues in one transaction.
func (s *Service) BulkResolve(ctx context.Context, actor activity.Actor, ids []int64, r Resolution) (BulkResult, error) {
	if err := r.validate(); err != nil {
		return BulkResult{}, err
	}
	r.Release = strings.TrimSpace(r.Release)
	return s.each(ctx, actor, ids, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		var relID any
		var rel int64
		if r.Kind == ResolveInRelease {
			id, err := releaseID(ctx, tx.Tx, r.Release, now)
			if err != nil {
				return false, err
			}
			rel, relID = id, id
		}
		if is.status == "resolved" && is.resolution.String == r.Kind && is.resolvedIn.Int64 == rel {
			return false, nil
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET status = 'resolved', resolution = ?, resolved_in_release_id = ?,
			resolved_at = ?, regressed_at = NULL, `+clearSnooze+`, updated_at = ? WHERE id = ?`,
			r.Kind, relID, now, now, is.id); err != nil {
			return false, err
		}
		d := map[string]any{"previous_status": is.status, "resolution": r.Kind}
		if r.Release != "" {
			d["release"] = r.Release
		}
		return true, record(ctx, tx, now, actor, "issue.resolve", is, d)
	})
}

func releaseID(ctx context.Context, tx *sql.Tx, version string, now int64) (int64, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO releases (version, created_at) VALUES (?, ?) ON CONFLICT (version) DO NOTHING`, version, now); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM releases WHERE version = ?`, version).Scan(&id)
	return id, err
}

// Unresolve puts a resolved or ignored issue back to unresolved (also clears a snooze).
func (s *Service) Unresolve(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	res, err := s.BulkUnresolve(ctx, actor, []int64{issueID})
	return len(res.Changed) == 1, err
}

// BulkUnresolve is Unresolve for many issues.
func (s *Service) BulkUnresolve(ctx context.Context, actor activity.Actor, ids []int64) (BulkResult, error) {
	return s.each(ctx, actor, ids, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		if is.status == "unresolved" {
			return false, nil
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET status = 'unresolved', resolution = NULL, resolved_in_release_id = NULL,
			resolved_at = NULL, regressed_at = NULL, `+clearSnooze+`, updated_at = ? WHERE id = ?`, now, is.id); err != nil {
			return false, err
		}
		return true, record(ctx, tx, now, actor, "issue.unresolve", is, map[string]any{"previous_status": is.status})
	})
}

// Ignore ignores an issue forever (no snooze condition): only Unresolve brings it back.
func (s *Service) Ignore(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	res, err := s.BulkIgnore(ctx, actor, []int64{issueID})
	return len(res.Changed) == 1, err
}

// BulkIgnore is Ignore for many issues.
func (s *Service) BulkIgnore(ctx context.Context, actor activity.Actor, ids []int64) (BulkResult, error) {
	return s.each(ctx, actor, ids, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		if is.status == "ignored" && !is.ignoreUntil.Valid && !is.ignoreTimes.Valid && !is.ignoreUsers.Valid {
			return false, nil
		}
		if err := setIgnored(ctx, tx, now, is, nil, 0, 0); err != nil {
			return false, err
		}
		return true, record(ctx, tx, now, actor, "issue.ignore", is, map[string]any{"previous_status": is.status})
	})
}

// SnoozeSpec is "ignore until": any condition met brings the issue back. Until is a time (zero = none);
// Events and Users are counts of further events / further affected users (0 = none). At least one is
// required.
type SnoozeSpec struct {
	Until  time.Time
	Events int64
	Users  int64
}

// Snooze ignores an issue until one of the conditions is met. The writer un-snoozes on the count
// conditions and ExpireSnoozes on the time condition. Snoozing an already snoozed issue replaces its
// conditions.
func (s *Service) Snooze(ctx context.Context, actor activity.Actor, issueID int64, sp SnoozeSpec) error {
	if sp.Until.IsZero() && sp.Events <= 0 && sp.Users <= 0 {
		return fmt.Errorf("%w: snooze needs a time, an event count or a user count", ErrInvalid)
	}
	if sp.Events < 0 || sp.Users < 0 {
		return fmt.Errorf("%w: snooze counts cannot be negative", ErrInvalid)
	}
	_, err := s.one(ctx, actor, issueID, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		var until *int64
		d := map[string]any{"previous_status": is.status}
		if !sp.Until.IsZero() {
			u := sp.Until.UnixMilli()
			if u <= now {
				return false, fmt.Errorf("%w: snooze time is in the past", ErrInvalid)
			}
			until = &u
			d["until"] = u
		}
		var times, users int64
		if sp.Events > 0 {
			times = is.timesSeen + sp.Events
			d["events"] = sp.Events
		}
		if sp.Users > 0 {
			users = is.userCount + sp.Users
			d["users"] = sp.Users
		}
		if err := setIgnored(ctx, tx, now, is, until, times, users); err != nil {
			return false, err
		}
		return true, record(ctx, tx, now, actor, "issue.snooze", is, d)
	})
	return err
}

func setIgnored(ctx context.Context, tx bun.Tx, now int64, is issueRow, until *int64, times, users int64) error {
	var t, u any
	if times > 0 {
		t = times
	}
	if users > 0 {
		u = users
	}
	var un any
	if until != nil {
		un = *until
	}
	_, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET status = 'ignored', resolution = NULL, resolved_in_release_id = NULL,
		resolved_at = NULL, regressed_at = NULL, ignore_until = ?, ignore_until_times_seen = ?, ignore_until_user_count = ?,
		updated_at = ? WHERE id = ?`, un, t, u, now, is.id)
	return err
}

// Assign assigns an issue to a user.
func (s *Service) Assign(ctx context.Context, actor activity.Actor, issueID, userID int64) (bool, error) {
	res, err := s.BulkAssign(ctx, actor, []int64{issueID}, userID)
	return len(res.Changed) == 1, err
}

// Unassign clears the assignee.
func (s *Service) Unassign(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	res, err := s.BulkAssign(ctx, actor, []int64{issueID}, 0)
	return len(res.Changed) == 1, err
}

// BulkAssign assigns many issues to userID; userID 0 unassigns them.
func (s *Service) BulkAssign(ctx context.Context, actor activity.Actor, ids []int64, userID int64) (BulkResult, error) {
	if userID < 0 {
		return BulkResult{}, fmt.Errorf("%w: bad user id", ErrInvalid)
	}
	if userID > 0 {
		if err := s.checkUser(ctx, userID); err != nil {
			return BulkResult{}, err
		}
	}
	return s.each(ctx, actor, ids, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		if is.assignee.Int64 == userID {
			return false, nil // both NULL/0 or the same user
		}
		var v any
		if userID > 0 {
			v = userID
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET assignee_user_id = ?, updated_at = ? WHERE id = ?`, v, now, is.id); err != nil {
			return false, err
		}
		action, d := "issue.assign", map[string]any{"assignee_user_id": userID}
		if is.assignee.Valid {
			d["previous_assignee_user_id"] = is.assignee.Int64
		}
		if userID == 0 {
			action = "issue.unassign"
			delete(d, "assignee_user_id")
		}
		return true, record(ctx, tx, now, actor, action, is, d)
	})
}

func (s *Service) checkUser(ctx context.Context, userID int64) error {
	if s.deps.Users == nil {
		return nil
	}
	ok, err := s.deps.Users.UserExists(ctx, userID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: user %d does not exist", ErrInvalid, userID)
	}
	return nil
}

// discardedHashesKey is the field of projects.inbound_filters the filters read (ingest/filters Config).
const discardedHashesKey = "discarded_hashes"

// maxDiscardedHashes is the filters' cap (filters.MaxHashes); more would be ignored by the filter.
const maxDiscardedHashes = 1000

// DiscardFuture adds every fingerprint hash of the issue to the project's inbound filter
// discarded_hashes, so future events of this issue are dropped before storing (D15). Agents are refused
// (D16). Existing events and the issue stay. false = all its hashes were already discarded.
func (s *Service) DiscardFuture(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	return s.discard(ctx, actor, issueID, true)
}

// StopDiscarding removes the issue's hashes from the discard list again.
func (s *Service) StopDiscarding(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	return s.discard(ctx, actor, issueID, false)
}

func (s *Service) discard(ctx context.Context, actor activity.Actor, issueID int64, add bool) (bool, error) {
	if !CanDiscard(actor) {
		return false, ErrAgentForbidden
	}
	var project int64
	changed, err := s.one(ctx, actor, issueID, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		project = is.project
		rows, err := tx.Tx.QueryContext(ctx, `SELECT hash FROM issue_fingerprints WHERE issue_id = ?`, is.id)
		if err != nil {
			return false, err
		}
		var hashes []string
		for rows.Next() {
			var h []byte
			if err := rows.Scan(&h); err != nil {
				_ = rows.Close()
				return false, err
			}
			hashes = append(hashes, hex.EncodeToString(h))
		}
		if err := rows.Close(); err != nil {
			return false, err
		}
		var raw string
		if err := tx.Tx.QueryRowContext(ctx, `SELECT inbound_filters FROM projects WHERE id = ?`, is.project).Scan(&raw); err != nil {
			return false, err
		}
		cfg := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return false, fmt.Errorf("project %d inbound_filters: %w", is.project, err)
		}
		var list []string
		if cur, ok := cfg[discardedHashesKey].([]any); ok {
			for _, v := range cur {
				if str, ok := v.(string); ok {
					list = append(list, str)
				}
			}
		}
		in := make(map[string]bool, len(list))
		for _, h := range list {
			in[strings.ToLower(strings.TrimSpace(h))] = true
		}
		target := make(map[string]bool, len(hashes))
		for _, h := range hashes {
			target[h] = true
		}
		var out []string
		n := 0
		if add {
			out = append(out, list...)
			for _, h := range hashes {
				if !in[h] {
					out = append(out, h)
					n++
				}
			}
			if len(out) > maxDiscardedHashes {
				return false, fmt.Errorf("%w: a project can discard at most %d fingerprints", ErrConflict, maxDiscardedHashes)
			}
		} else {
			for _, h := range list {
				if target[strings.ToLower(strings.TrimSpace(h))] {
					n++
					continue
				}
				out = append(out, h)
			}
		}
		// Discarding also ignores the issue forever (as Sentry does); stopping leaves the status alone.
		ignoreToo := add && !(is.status == "ignored" && !is.ignoreUntil.Valid && !is.ignoreTimes.Valid && !is.ignoreUsers.Valid)
		if n == 0 && !ignoreToo {
			return false, nil
		}
		if ignoreToo {
			if err := setIgnored(ctx, tx, now, is, nil, 0, 0); err != nil {
				return false, err
			}
		}
		if n == 0 {
			return true, record(ctx, tx, now, actor, "issue.ignore", is, map[string]any{"previous_status": is.status})
		}
		if len(out) == 0 {
			delete(cfg, discardedHashesKey)
		} else {
			cfg[discardedHashesKey] = out
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			return false, err
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE projects SET inbound_filters = ?, updated_at = ? WHERE id = ?`, string(b), now, is.project); err != nil {
			return false, err
		}
		action := "issue.discard"
		if !add {
			action = "issue.stop_discard"
		}
		d := map[string]any{"hashes": n}
		if ignoreToo {
			d["previous_status"] = is.status
		}
		return true, record(ctx, tx, now, actor, action, is, d)
	})
	if err == nil && changed && s.deps.Projects != nil {
		s.deps.Projects.InvalidateProject(project)
	}
	return changed, err
}
