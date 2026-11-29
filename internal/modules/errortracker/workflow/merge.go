package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// MergeResult lists the source issues that were merged into the target.
type MergeResult struct {
	Merged []int64
}

// Merge merges the source issues into target (same project): fingerprints, redirects, counters, affected
// users, tags, hourly counts, watchers and comments move to the target; events are re-pointed in chunks
// (one transaction per chunk, so ingest interleaves); the source's short id becomes a redirect to the
// target; the source row is deleted. Each source is atomic in its last transaction, with one
// "issue.merge" entry (target = the target issue). Sources are merged in order, so after an error the
// earlier ones stay merged. The store's hash cache is invalidated around each source's last transaction.
func (s *Service) Merge(ctx context.Context, actor activity.Actor, targetID int64, sourceIDs []int64) (MergeResult, error) {
	var out MergeResult
	if err := s.validActor(actor); err != nil {
		return out, err
	}
	sources, err := cleanIDs(sourceIDs)
	if err != nil {
		return out, err
	}
	for _, src := range sources {
		if src == targetID {
			return out, fmt.Errorf("%w: cannot merge an issue into itself", ErrInvalid)
		}
	}
	if err := s.checkSameProject(ctx, targetID, sources); err != nil {
		return out, err
	}
	for _, src := range sources {
		moved, err := s.drainEvents(ctx, src, targetID)
		if err != nil {
			return out, err
		}
		err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			// The cache flag is raised before the commit, so the writer's next batch (which can only start
			// after this commit) rebuilds its cache from the committed state.
			s.invalidateCache()
			return s.mergeOne(ctx, tx, actor, targetID, src, moved)
		})
		s.invalidateCache()
		if err != nil {
			return out, err
		}
		out.Merged = append(out.Merged, src)
	}
	return out, nil
}

func (s *Service) checkSameProject(ctx context.Context, targetID int64, sources []int64) error {
	var tp int64
	if err := s.db.Read().QueryRowContext(ctx, `SELECT project_id FROM issues WHERE id = ?`, targetID).Scan(&tp); err != nil {
		return fmt.Errorf("%w: issue %d", ErrNotFound, targetID)
	}
	for _, src := range sources {
		var sp int64
		if err := s.db.Read().QueryRowContext(ctx, `SELECT project_id FROM issues WHERE id = ?`, src).Scan(&sp); err != nil {
			return fmt.Errorf("%w: issue %d", ErrNotFound, src)
		}
		if sp != tp {
			return fmt.Errorf("%w: issues %d and %d belong to different projects", ErrConflict, src, targetID)
		}
	}
	return nil
}

// drainEvents re-points the source's events to the target in chunks, each its own transaction.
func (s *Service) drainEvents(ctx context.Context, src, target int64) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			res, err := tx.Tx.ExecContext(ctx, `UPDATE events SET issue_id = ? WHERE id IN
				(SELECT id FROM events WHERE issue_id = ? LIMIT ?)`, target, src, s.chunk)
			if err != nil {
				return err
			}
			n, _ = res.RowsAffected()
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(s.chunk) {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

func (s *Service) mergeOne(ctx context.Context, tx bun.Tx, actor activity.Actor, targetID, srcID, movedBefore int64) error {
	now := s.clock.Now().UnixMilli()
	src, err := loadIssue(ctx, tx.Tx, srcID)
	if err != nil {
		return err
	}
	tgt, err := loadIssue(ctx, tx.Tx, targetID)
	if err != nil {
		return err
	}
	if src.project != tgt.project {
		return fmt.Errorf("%w: issues belong to different projects", ErrConflict)
	}
	exec := func(q string, args ...any) (int64, error) {
		res, err := tx.Tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, fmt.Errorf("merge %d into %d: %w", srcID, targetID, err)
		}
		n, _ := res.RowsAffected()
		return n, nil
	}
	// Events that arrived since the chunk loop ended.
	late, err := exec(`UPDATE events SET issue_id = ? WHERE issue_id = ?`, targetID, srcID)
	if err != nil {
		return err
	}
	// New events of every hash of the source now land in the target.
	if _, err := exec(`UPDATE issue_fingerprints SET issue_id = ? WHERE issue_id = ?`, targetID, srcID); err != nil {
		return err
	}
	if _, err := exec(`UPDATE issue_redirects SET issue_id = ? WHERE issue_id = ?`, targetID, srcID); err != nil {
		return err
	}
	if _, err := exec(`INSERT INTO issue_redirects (project_id, short_id, issue_id, created_at) VALUES (?, ?, ?, ?)`,
		src.project, src.shortID, targetID, now); err != nil {
		return err
	}
	// Affected users, then the exact count below.
	if _, err := exec(`INSERT INTO issue_users (issue_id, user_hash, first_seen)
		SELECT ?, user_hash, first_seen FROM issue_users WHERE issue_id = ?
		ON CONFLICT DO UPDATE SET first_seen = min(first_seen, excluded.first_seen)`, targetID, srcID); err != nil {
		return err
	}
	// Tags: keys, values, then values_seen recomputed.
	if _, err := exec(`INSERT INTO issue_tag_keys (issue_id, key, times_seen, values_seen)
		SELECT ?, key, times_seen, values_seen FROM issue_tag_keys WHERE issue_id = ?
		ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen`, targetID, srcID); err != nil {
		return err
	}
	if _, err := exec(`INSERT INTO issue_tag_values (issue_id, key, value, project_id, times_seen, first_seen, last_seen)
		SELECT ?, key, value, project_id, times_seen, first_seen, last_seen FROM issue_tag_values WHERE issue_id = ?
		ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen,
			first_seen = min(first_seen, excluded.first_seen), last_seen = max(last_seen, excluded.last_seen)`, targetID, srcID); err != nil {
		return err
	}
	if _, err := exec(`UPDATE issue_tag_keys SET values_seen = max(1, (SELECT count(*) FROM issue_tag_values v
		WHERE v.issue_id = issue_tag_keys.issue_id AND v.key = issue_tag_keys.key)) WHERE issue_id = ?`, targetID); err != nil {
		return err
	}
	if _, err := exec(`INSERT INTO issue_hourly_counts (issue_id, bucket_start, times_seen)
		SELECT ?, bucket_start, times_seen FROM issue_hourly_counts WHERE issue_id = ?
		ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen`, targetID, srcID); err != nil {
		return err
	}
	if _, err := exec(`INSERT OR IGNORE INTO issue_watchers (issue_id, user_id, created_at)
		SELECT ?, user_id, created_at FROM issue_watchers WHERE issue_id = ?`, targetID, srcID); err != nil {
		return err
	}
	if _, err := exec(`UPDATE issue_comments SET issue_id = ? WHERE issue_id = ?`, targetID, srcID); err != nil {
		return err
	}
	// Counters. first_release_id follows the earlier first_seen.
	if _, err := exec(`UPDATE issues SET times_seen = times_seen + ?,
		first_release_id = CASE WHEN ? < first_seen THEN COALESCE(?, first_release_id) ELSE first_release_id END,
		first_seen = min(first_seen, ?), last_seen = max(last_seen, ?),
		user_count = (SELECT count(*) FROM issue_users WHERE issue_id = ?), updated_at = ? WHERE id = ?`,
		src.timesSeen, src.firstSeen, src.firstRelease, src.firstSeen, src.lastSeen, targetID, now, targetID); err != nil {
		return err
	}
	// The source goes; what is left of its aggregates cascades with it.
	if _, err := exec(`DELETE FROM issues WHERE id = ?`, srcID); err != nil {
		return err
	}
	return activity.Record(ctx, tx, time.UnixMilli(now).UTC(), actor, activity.Entry{
		Action: "issue.merge", TargetType: "issue", TargetID: targetID, ProjectID: tgt.project,
		Details: map[string]any{"source_issue_id": srcID, "source_short_id": src.shortID, "source_title": src.title,
			"events_moved": movedBefore + late, "times_seen_added": src.timesSeen},
	})
}

// DeleteIssue deletes an issue: its events in chunks (so the writer is never held for long), then the row
// and everything that cascades from it. Agents are refused (D16). One "issue.delete" entry is written with
// the row deletion.
func (s *Service) DeleteIssue(ctx context.Context, actor activity.Actor, issueID int64) error {
	if !CanDelete(actor) {
		return ErrAgentForbidden
	}
	if err := s.validActor(actor); err != nil {
		return err
	}
	var exists int64
	if err := s.db.Read().QueryRowContext(ctx, `SELECT id FROM issues WHERE id = ?`, issueID).Scan(&exists); err != nil {
		return fmt.Errorf("%w: issue %d", ErrNotFound, issueID)
	}
	var deleted int64
	for {
		var n int64
		err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			res, err := tx.Tx.ExecContext(ctx, `DELETE FROM events WHERE id IN (SELECT id FROM events WHERE issue_id = ? LIMIT ?)`, issueID, s.chunk)
			if err != nil {
				return err
			}
			n, _ = res.RowsAffected()
			return nil
		})
		if err != nil {
			return err
		}
		deleted += n
		if n < int64(s.chunk) {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		s.invalidateCache()
		now := s.clock.Now().UnixMilli()
		is, err := loadIssue(ctx, tx.Tx, issueID)
		if err != nil {
			return err
		}
		late, err := tx.Tx.ExecContext(ctx, `DELETE FROM events WHERE issue_id = ?`, issueID)
		if err != nil {
			return err
		}
		n, _ := late.RowsAffected()
		if _, err := tx.Tx.ExecContext(ctx, `DELETE FROM issues WHERE id = ?`, issueID); err != nil {
			return err
		}
		return record(ctx, tx, now, actor, "issue.delete", is, map[string]any{"short_id": is.shortID, "title": is.title,
			"events_deleted": deleted + n})
	})
	s.invalidateCache()
	return err
}
