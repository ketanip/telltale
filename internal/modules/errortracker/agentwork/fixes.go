package agentwork

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// Fix statuses, providers, kinds and resolve-on-merge choices.
const (
	FixOpen   = "open"
	FixMerged = "merged"
	FixClosed = "closed"

	ProviderGitHub = "github"
	ProviderGitLab = "gitlab"
	ProviderOther  = "other"

	KindPullRequest = "pull_request"
	KindCommit      = "commit"
	KindOther       = "other"

	ResolveNone        = "none"
	ResolveNow         = "now"
	ResolveNextRelease = "next_release"
)

var (
	fixStatuses     = []string{FixOpen, FixMerged, FixClosed}
	resolveChoices  = []string{ResolveNone, ResolveNow, ResolveNextRelease}
	maxFixTitleRune = 300
)

// Fix is a PR, MR or commit linked to an issue.
type Fix struct {
	ID             int64
	IssueID        int64
	URL            string
	Provider       string
	Kind           string
	Title          string
	Status         string
	ResolveOnMerge string
	LinkedByType   activity.ActorType
	LinkedByID     int64
	LinkedByName   string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	MergedAt       *time.Time
}

// NewFix links a fix. Status "" = open; ResolveOnMerge "" = none.
type NewFix struct {
	URL            string
	Title          string
	Status         string
	ResolveOnMerge string
}

// FixUpdate changes a fix; nil fields stay. Status merged runs the merge path (MarkMerged).
type FixUpdate struct {
	Title          *string
	Status         *string
	ResolveOnMerge *string
}

// DetectProvider names the code host and the kind of link from a URL: GitHub (/pull/N, /commit/SHA),
// GitLab (any host containing "gitlab": /-/merge_requests/N, /-/commit/SHA), anything else other.
func DetectProvider(raw string) (provider, kind string) {
	u, err := url.Parse(raw)
	if err != nil {
		return ProviderOther, KindOther
	}
	host := strings.ToLower(u.Hostname())
	path := u.Path
	switch {
	case host == "github.com" || host == "www.github.com":
		provider = ProviderGitHub
	case strings.Contains(host, "gitlab"):
		provider = ProviderGitLab
	default:
		provider = ProviderOther
	}
	switch {
	case strings.Contains(path, "/pull/") || strings.Contains(path, "/merge_requests/") || strings.Contains(path, "/pull-requests/"):
		kind = KindPullRequest
	case strings.Contains(path, "/commit/") || strings.Contains(path, "/commits/"):
		kind = KindCommit
	default:
		kind = KindOther
	}
	return provider, kind
}

func cleanFixURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if err := checkURL(s); err != nil {
		return "", err
	}
	return s, nil
}

func cleanTitle(t string) (string, error) {
	t = strings.TrimSpace(t)
	if utf8.RuneCountInString(t) > maxFixTitleRune {
		return "", fmt.Errorf("%w: a fix title is at most %d characters", ErrInvalid, maxFixTitleRune)
	}
	return t, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

const fixColumns = `id, issue_id, url, provider, kind, title, status, resolve_on_merge, linked_by_type, linked_by_id,
	linked_by_name, created_at, updated_at, merged_at`

func scanFix(r interface{ Scan(...any) error }) (Fix, error) {
	var f Fix
	var title sql.NullString
	var typ string
	var created, updated int64
	var merged sql.NullInt64
	err := r.Scan(&f.ID, &f.IssueID, &f.URL, &f.Provider, &f.Kind, &title, &f.Status, &f.ResolveOnMerge, &typ, &f.LinkedByID,
		&f.LinkedByName, &created, &updated, &merged)
	f.Title, f.LinkedByType = title.String, activity.ActorType(typ)
	f.CreatedAt, f.UpdatedAt, f.MergedAt = fromMS(created), fromMS(updated), nullMS(merged)
	return f, err
}

func loadFix(ctx context.Context, q bun.IDB, id int64) (Fix, error) {
	f, err := scanFix(q.QueryRowContext(ctx, `SELECT `+fixColumns+` FROM issue_fixes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return f, fmt.Errorf("%w: fix %d", ErrNotFound, id)
	}
	return f, err
}

func fixDetails(f Fix) map[string]any {
	return map[string]any{"fix_id": f.ID, "url": f.URL, "provider": f.Provider, "kind": f.Kind, "status": f.Status}
}

// LinkFix links a fix URL to an issue and records issue.fix_link. The same URL twice is ErrConflict.
func (s *Service) LinkFix(ctx context.Context, actor activity.Actor, issueID int64, in NewFix) (Fix, error) {
	var out Fix
	if err := validActor(actor); err != nil {
		return out, err
	}
	u, err := cleanFixURL(in.URL)
	if err != nil {
		return out, err
	}
	title, err := cleanTitle(in.Title)
	if err != nil {
		return out, err
	}
	status := in.Status
	if status == "" {
		status = FixOpen
	}
	if !slices.Contains(fixStatuses, status) {
		return out, fmt.Errorf("%w: status is open, merged or closed", ErrInvalid)
	}
	rom := in.ResolveOnMerge
	if rom == "" {
		rom = ResolveNone
	}
	if !slices.Contains(resolveChoices, rom) {
		return out, fmt.Errorf("%w: resolve_on_merge is none, now or next_release", ErrInvalid)
	}
	provider, kind := DetectProvider(u)
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now()
		is, err := loadIssue(ctx, tx, issueID)
		if err != nil {
			return err
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM issue_fixes WHERE issue_id = ? AND url = ?`, issueID, u).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return fmt.Errorf("%w: this URL is already linked to the issue", ErrConflict)
		}
		var merged any
		if status == FixMerged {
			merged = ms(now)
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO issue_fixes (issue_id, url, provider, kind, title, status, resolve_on_merge,
			linked_by_type, linked_by_id, linked_by_name, created_at, updated_at, merged_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, issueID, u, provider, kind, nullStr(title), status, rom,
			string(actor.Type), *actor.ID, actor.Name, ms(now), ms(now), merged).Scan(&id); err != nil {
			return err
		}
		out, err = loadFix(ctx, tx, id)
		if err != nil {
			return err
		}
		d := fixDetails(out)
		d["resolve_on_merge"] = rom
		return record(ctx, tx, now, actor, "issue.fix_link", is, d)
	})
	if err != nil {
		return Fix{}, err
	}
	return out, nil
}

// ListFixes returns an issue's fixes, oldest first.
func (s *Service) ListFixes(ctx context.Context, issueID int64) ([]Fix, error) {
	if _, err := loadIssue(ctx, s.db.Read(), issueID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+fixColumns+` FROM issue_fixes WHERE issue_id = ? ORDER BY created_at, id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Fix{}
	for rows.Next() {
		f, err := scanFix(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GetFix returns one fix.
func (s *Service) GetFix(ctx context.Context, fixID int64) (Fix, error) {
	return loadFix(ctx, s.db.Read(), fixID)
}

// UpdateFix changes a fix's title, status or resolve-on-merge choice and records issue.fix_update.
// Setting status merged goes through MarkMerged (which may resolve the issue).
func (s *Service) UpdateFix(ctx context.Context, actor activity.Actor, fixID int64, up FixUpdate) (Fix, bool, error) {
	if err := validActor(actor); err != nil {
		return Fix{}, false, err
	}
	if up.Status != nil && *up.Status == FixMerged {
		cur, err := s.GetFix(ctx, fixID)
		if err != nil {
			return Fix{}, false, err
		}
		if up.Title != nil || up.ResolveOnMerge != nil {
			if _, _, err := s.UpdateFix(ctx, actor, fixID, FixUpdate{Title: up.Title, ResolveOnMerge: up.ResolveOnMerge}); err != nil {
				return Fix{}, false, err
			}
		}
		res, err := s.MarkMerged(ctx, actor, cur.IssueID, MergedInput{FixID: fixID})
		return res.Fix, res.Changed, err
	}
	var out Fix
	var changed bool
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		changed = false
		now := s.clock.Now()
		f, err := loadFix(ctx, tx, fixID)
		if err != nil {
			return err
		}
		is, err := loadIssue(ctx, tx, f.IssueID)
		if err != nil {
			return err
		}
		before := map[string]any{}
		after := map[string]any{}
		if up.Title != nil {
			t, err := cleanTitle(*up.Title)
			if err != nil {
				return err
			}
			if t != f.Title {
				before["title"], after["title"] = f.Title, t
				f.Title = t
			}
		}
		if up.Status != nil {
			if !slices.Contains(fixStatuses, *up.Status) {
				return fmt.Errorf("%w: status is open, merged or closed", ErrInvalid)
			}
			if *up.Status != f.Status {
				before["status"], after["status"] = f.Status, *up.Status
				f.Status = *up.Status
				f.MergedAt = nil
			}
		}
		if up.ResolveOnMerge != nil {
			if !slices.Contains(resolveChoices, *up.ResolveOnMerge) {
				return fmt.Errorf("%w: resolve_on_merge is none, now or next_release", ErrInvalid)
			}
			if *up.ResolveOnMerge != f.ResolveOnMerge {
				before["resolve_on_merge"], after["resolve_on_merge"] = f.ResolveOnMerge, *up.ResolveOnMerge
				f.ResolveOnMerge = *up.ResolveOnMerge
			}
		}
		out = f
		if len(after) == 0 {
			return nil
		}
		var merged any
		if f.MergedAt != nil {
			merged = ms(*f.MergedAt)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE issue_fixes SET title = ?, status = ?, resolve_on_merge = ?, merged_at = ?,
			updated_at = ? WHERE id = ?`, nullStr(f.Title), f.Status, f.ResolveOnMerge, merged, ms(now), fixID); err != nil {
			return err
		}
		changed = true
		out.UpdatedAt = now.UTC()
		return record(ctx, tx, now, actor, "issue.fix_update", is, map[string]any{"fix_id": fixID, "before": before, "after": after})
	})
	return out, changed, err
}

// UnlinkFix removes a fix link (the activity log keeps the history) and records issue.fix_unlink.
func (s *Service) UnlinkFix(ctx context.Context, actor activity.Actor, fixID int64) error {
	if err := validActor(actor); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now()
		f, err := loadFix(ctx, tx, fixID)
		if err != nil {
			return err
		}
		is, err := loadIssue(ctx, tx, f.IssueID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM issue_fixes WHERE id = ?`, fixID); err != nil {
			return err
		}
		return record(ctx, tx, now, actor, "issue.fix_unlink", is, fixDetails(f))
	})
}

// MergedInput names the fix CI reports merged: FixID, or URL (linked first when it is not yet), or neither
// when the issue has exactly one open fix. Resolution overrides the fix's resolve_on_merge ("" = keep).
type MergedInput struct {
	FixID      int64
	URL        string
	Title      string
	Resolution string // "", none, now, next_release
}

// MergedResult is what MarkMerged did.
type MergedResult struct {
	Fix      Fix
	Changed  bool   // the fix became merged now (false: it already was)
	Resolved bool   // the issue was resolved by this call
	Resolve  string // the resolution applied: none, now, next_release
}

// MarkMerged marks a fix merged (issue.fix_merged) and, per its resolve_on_merge (or in.Resolution),
// resolves the issue now or in the next release through the Resolver. A second call for a merged fix only
// retries the resolve.
func (s *Service) MarkMerged(ctx context.Context, actor activity.Actor, issueID int64, in MergedInput) (MergedResult, error) {
	var res MergedResult
	if err := validActor(actor); err != nil {
		return res, err
	}
	if in.Resolution != "" && !slices.Contains(resolveChoices, in.Resolution) {
		return res, fmt.Errorf("%w: resolution is none, now or next_release", ErrInvalid)
	}
	var u string
	if in.URL != "" {
		var err error
		if u, err = cleanFixURL(in.URL); err != nil {
			return res, err
		}
	}
	title, err := cleanTitle(in.Title)
	if err != nil {
		return res, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res = MergedResult{}
		now := s.clock.Now()
		is, err := loadIssue(ctx, tx, issueID)
		if err != nil {
			return err
		}
		var f Fix
		switch {
		case in.FixID != 0:
			if f, err = loadFix(ctx, tx, in.FixID); err != nil {
				return err
			}
			if f.IssueID != issueID {
				return fmt.Errorf("%w: fix %d", ErrNotFound, in.FixID)
			}
		case u != "":
			f, err = scanFix(tx.QueryRowContext(ctx, `SELECT `+fixColumns+` FROM issue_fixes WHERE issue_id = ? AND url = ?`, issueID, u))
			if errors.Is(err, sql.ErrNoRows) {
				provider, kind := DetectProvider(u)
				rom := in.Resolution
				if rom == "" {
					rom = ResolveNone
				}
				var id int64
				if err := tx.QueryRowContext(ctx, `INSERT INTO issue_fixes (issue_id, url, provider, kind, title, status,
					resolve_on_merge, linked_by_type, linked_by_id, linked_by_name, created_at, updated_at, merged_at)
					VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?, NULL) RETURNING id`, issueID, u, provider, kind, nullStr(title), rom,
					string(actor.Type), *actor.ID, actor.Name, ms(now), ms(now)).Scan(&id); err != nil {
					return err
				}
				if f, err = loadFix(ctx, tx, id); err != nil {
					return err
				}
				if err := record(ctx, tx, now, actor, "issue.fix_link", is, fixDetails(f)); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		default:
			rows, err := tx.QueryContext(ctx, `SELECT `+fixColumns+` FROM issue_fixes WHERE issue_id = ? AND status = 'open'`, issueID)
			if err != nil {
				return err
			}
			var open []Fix
			for rows.Next() {
				x, err := scanFix(rows)
				if err != nil {
					_ = rows.Close()
					return err
				}
				open = append(open, x)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if len(open) != 1 {
				return fmt.Errorf("%w: the issue has %d open fixes; name the fix by fix_id or url", ErrInvalid, len(open))
			}
			f = open[0]
		}
		res.Resolve = f.ResolveOnMerge
		if in.Resolution != "" {
			res.Resolve = in.Resolution
		}
		if f.Status != FixMerged {
			if _, err := tx.ExecContext(ctx, `UPDATE issue_fixes SET status = 'merged', merged_at = ?, updated_at = ? WHERE id = ?`,
				ms(now), ms(now), f.ID); err != nil {
				return err
			}
			f.Status, f.UpdatedAt = FixMerged, now.UTC()
			t := now.UTC()
			f.MergedAt = &t
			res.Changed = true
			d := fixDetails(f)
			d["resolve"] = res.Resolve
			if err := record(ctx, tx, now, actor, "issue.fix_merged", is, d); err != nil {
				return err
			}
		}
		res.Fix = f
		return nil
	})
	if err != nil {
		return MergedResult{}, err
	}
	if res.Resolve == ResolveNone || res.Resolve == "" {
		return res, nil
	}
	if s.res == nil {
		return res, fmt.Errorf("agentwork: resolve on merge is not wired")
	}
	kind := workflow.ResolveNow
	if res.Resolve == ResolveNextRelease {
		kind = workflow.ResolveInNextRelease
	}
	changed, err := s.res.Resolve(ctx, actor, issueID, workflow.Resolution{Kind: kind})
	if err != nil {
		return res, err
	}
	res.Resolved = changed
	return res, nil
}
