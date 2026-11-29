package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// MaxCommentLength is the longest comment body in characters.
const MaxCommentLength = 20000

// Comment is one comment of an issue's thread.
type Comment struct {
	ID         int64
	IssueID    int64
	AuthorType activity.ActorType // user | agent
	AuthorID   int64
	AuthorName string
	Body       string
	CreatedAt  time.Time
	EditedAt   *time.Time
}

func cleanBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if n := utf8.RuneCountInString(body); n < 1 || n > MaxCommentLength {
		return "", fmt.Errorf("%w: a comment is 1 to %d characters", ErrInvalid, MaxCommentLength)
	}
	return body, nil
}

func commentAuthor(actor activity.Actor) error {
	if actor.Type == activity.ActorSystem {
		return fmt.Errorf("%w: only people and agents write comments", ErrForbidden)
	}
	return nil
}

// AddComment adds a comment to an issue. The author is the actor.
func (s *Service) AddComment(ctx context.Context, actor activity.Actor, issueID int64, body string) (Comment, error) {
	var c Comment
	if err := s.validActor(actor); err != nil {
		return c, err
	}
	if err := commentAuthor(actor); err != nil {
		return c, err
	}
	body, err := cleanBody(body)
	if err != nil {
		return c, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now().UnixMilli()
		is, err := loadIssue(ctx, tx.Tx, issueID)
		if err != nil {
			return err
		}
		res, err := tx.Tx.ExecContext(ctx, `INSERT INTO issue_comments (issue_id, author_type, author_id, author_name, body, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, issueID, string(actor.Type), *actor.ID, actor.Name, body, now)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		c = Comment{ID: id, IssueID: issueID, AuthorType: actor.Type, AuthorID: *actor.ID, AuthorName: actor.Name,
			Body: body, CreatedAt: time.UnixMilli(now).UTC()}
		return record(ctx, tx, now, actor, "issue.comment", is, map[string]any{"comment_id": id, "length": utf8.RuneCountInString(body)})
	})
	return c, err
}

// loadOwnComment returns the comment's issue row, checking it exists, is not deleted and is the actor's own.
func loadOwnComment(ctx context.Context, tx *sql.Tx, actor activity.Actor, commentID int64) (issueRow, error) {
	var issueID, authorID int64
	var authorType string
	var deleted sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT issue_id, author_type, author_id, deleted_at FROM issue_comments WHERE id = ?`, commentID).
		Scan(&issueID, &authorType, &authorID, &deleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return issueRow{}, fmt.Errorf("%w: comment %d", ErrNotFound, commentID)
	}
	if err != nil {
		return issueRow{}, err
	}
	if authorType != string(actor.Type) || actor.ID == nil || authorID != *actor.ID {
		return issueRow{}, fmt.Errorf("%w: you can only change your own comments", ErrForbidden)
	}
	return loadIssue(ctx, tx, issueID)
}

// EditComment changes the body of the actor's own comment.
func (s *Service) EditComment(ctx context.Context, actor activity.Actor, commentID int64, body string) error {
	if err := s.validActor(actor); err != nil {
		return err
	}
	if err := commentAuthor(actor); err != nil {
		return err
	}
	body, err := cleanBody(body)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now().UnixMilli()
		is, err := loadOwnComment(ctx, tx.Tx, actor, commentID)
		if err != nil {
			return err
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE issue_comments SET body = ?, edited_at = ? WHERE id = ?`, body, now, commentID); err != nil {
			return err
		}
		return record(ctx, tx, now, actor, "issue.comment_edit", is, map[string]any{"comment_id": commentID, "length": utf8.RuneCountInString(body)})
	})
}

// DeleteComment soft-deletes the actor's own comment: it disappears from the thread, the row stays.
func (s *Service) DeleteComment(ctx context.Context, actor activity.Actor, commentID int64) error {
	if err := s.validActor(actor); err != nil {
		return err
	}
	if err := commentAuthor(actor); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now().UnixMilli()
		is, err := loadOwnComment(ctx, tx.Tx, actor, commentID)
		if err != nil {
			return err
		}
		if _, err := tx.Tx.ExecContext(ctx, `UPDATE issue_comments SET deleted_at = ? WHERE id = ?`, now, commentID); err != nil {
			return err
		}
		return record(ctx, tx, now, actor, "issue.comment_delete", is, map[string]any{"comment_id": commentID})
	})
}

// ListComments returns the issue's thread, oldest first, without deleted comments.
func (s *Service) ListComments(ctx context.Context, issueID int64) ([]Comment, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id, author_type, author_id, author_name, body, created_at, edited_at
		FROM issue_comments WHERE issue_id = ? AND deleted_at IS NULL ORDER BY created_at, id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Comment
	for rows.Next() {
		c := Comment{IssueID: issueID}
		var typ string
		var created int64
		var edited sql.NullInt64
		if err := rows.Scan(&c.ID, &typ, &c.AuthorID, &c.AuthorName, &c.Body, &created, &edited); err != nil {
			return nil, err
		}
		c.AuthorType = activity.ActorType(typ)
		c.CreatedAt = time.UnixMilli(created).UTC()
		if edited.Valid {
			t := time.UnixMilli(edited.Int64).UTC()
			c.EditedAt = &t
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Watch makes the acting person a watcher of the issue. Only people watch (D15); false = already watching.
func (s *Service) Watch(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	return s.setWatch(ctx, actor, issueID, true)
}

// Unwatch removes the acting person from the issue's watchers.
func (s *Service) Unwatch(ctx context.Context, actor activity.Actor, issueID int64) (bool, error) {
	return s.setWatch(ctx, actor, issueID, false)
}

func (s *Service) setWatch(ctx context.Context, actor activity.Actor, issueID int64, on bool) (bool, error) {
	if err := s.validActor(actor); err != nil {
		return false, err
	}
	if actor.Type != activity.ActorUser {
		return false, fmt.Errorf("%w: only people watch issues", ErrForbidden)
	}
	return s.one(ctx, actor, issueID, func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error) {
		var res sql.Result
		var err error
		action := "issue.watch"
		if on {
			res, err = tx.Tx.ExecContext(ctx, `INSERT INTO issue_watchers (issue_id, user_id, created_at) VALUES (?, ?, ?)
				ON CONFLICT DO NOTHING`, is.id, *actor.ID, now)
		} else {
			action = "issue.unwatch"
			res, err = tx.Tx.ExecContext(ctx, `DELETE FROM issue_watchers WHERE issue_id = ? AND user_id = ?`, is.id, *actor.ID)
		}
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return false, nil
		}
		return true, record(ctx, tx, now, actor, action, is, nil)
	})
}

// Watchers returns the user ids watching the issue (for notifications).
func (s *Service) Watchers(ctx context.Context, issueID int64) ([]int64, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT user_id FROM issue_watchers WHERE issue_id = ? ORDER BY user_id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
