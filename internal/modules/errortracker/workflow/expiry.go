package workflow

import (
	"context"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// SnoozeActorName is the activity actor of snooze expiry (system, D18).
const SnoozeActorName = "snooze-expiry"

const expiryBatch = 500

// ExpireSnoozes un-snoozes issues whose snooze time has passed (the batch writer only checks a snooze
// when an event arrives). Each gets an "issue.unsnooze" entry (actor system "snooze-expiry", reason
// "until") and, after commit, an errortracker.IssueUnsnoozed event on Deps.Publisher. It returns how many
// issues it un-snoozed.
func (s *Service) ExpireSnoozes(ctx context.Context) (int, error) {
	actor := activity.SystemActor(SnoozeActorName)
	total := 0
	for {
		var evs []eventbus.Event
		err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			evs = nil
			now := s.clock.Now().UnixMilli()
			rows, err := tx.Tx.QueryContext(ctx, `SELECT id FROM issues WHERE status = 'ignored' AND ignore_until IS NOT NULL
				AND ignore_until <= ? ORDER BY ignore_until LIMIT ?`, now, expiryBatch)
			if err != nil {
				return err
			}
			var ids []int64
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close()
					return err
				}
				ids = append(ids, id)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			for _, id := range ids {
				is, err := loadIssue(ctx, tx.Tx, id)
				if err != nil {
					return err
				}
				if _, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET status = 'unresolved', `+clearSnooze+`, updated_at = ? WHERE id = ?`, now, id); err != nil {
					return err
				}
				if err := record(ctx, tx, now, actor, "issue.unsnooze", is,
					map[string]any{"previous_status": "ignored", "reason": errortracker.UnsnoozeUntil}); err != nil {
					return err
				}
				evs = append(evs, errortracker.IssueUnsnoozed{IssueID: id, ProjectID: is.project, ShortID: is.shortID,
					Title: is.title, Reason: errortracker.UnsnoozeUntil, UnsnoozedAt: time.UnixMilli(now).UTC()})
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += len(evs)
		if len(evs) > 0 && s.deps.Publisher != nil {
			if err := s.deps.Publisher.Publish(ctx, evs...); err != nil {
				s.log.Warn("publish unsnoozed", "err", err)
			}
		}
		if len(evs) < expiryBatch {
			return total, nil
		}
	}
}

// Run calls ExpireSnoozes every interval until ctx is done. wire.go starts it in a goroutine.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := s.ExpireSnoozes(ctx); err != nil {
				s.log.Error("expire snoozes", "err", err)
			} else if n > 0 {
				s.log.Info("snoozes expired", "issues", n)
			}
		}
	}
}
