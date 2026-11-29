package agentwork

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Note kinds.
const (
	NoteAnalysis  = "analysis"
	NoteRootCause = "root_cause"
	NoteFixPlan   = "fix_plan"
	NoteProgress  = "progress"
	NoteHandoff   = "handoff"
)

// NoteKinds lists every kind, in display order.
var NoteKinds = []string{NoteAnalysis, NoteRootCause, NoteFixPlan, NoteProgress, NoteHandoff}

// Limits.
const (
	MaxNoteLength = 20000
	MaxNoteLinks  = 20
	maxLinkURL    = 2048
	maxLinkTitle  = 200
)

// Link is a reference attached to a note.
type Link struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// NewNote is what a caller writes.
type NewNote struct {
	Kind       string
	Body       string // Markdown
	Confidence *float64
	Links      []Link
}

// Note is one stored note with its ratings.
type Note struct {
	ID         int64
	IssueID    int64
	Kind       string
	AuthorType activity.ActorType // user | agent
	AuthorID   int64
	AuthorName string
	Body       string
	Confidence *float64
	Links      []Link
	CreatedAt  time.Time
	Helpful    int // people who rated +1
	Unhelpful  int // people who rated -1
	MyRating   int // the viewer's rating (+1, -1, 0 = none); ListNotes with a viewer
}

func cleanNote(n NewNote) (NewNote, error) {
	if !slices.Contains(NoteKinds, n.Kind) {
		return n, fmt.Errorf("%w: kind must be one of %s", ErrInvalid, strings.Join(NoteKinds, ", "))
	}
	n.Body = strings.TrimSpace(n.Body)
	if c := utf8.RuneCountInString(n.Body); c < 1 || c > MaxNoteLength {
		return n, fmt.Errorf("%w: a note is 1 to %d characters", ErrInvalid, MaxNoteLength)
	}
	if n.Confidence != nil && (*n.Confidence < 0 || *n.Confidence > 1) {
		return n, fmt.Errorf("%w: confidence is between 0 and 1", ErrInvalid)
	}
	if len(n.Links) > MaxNoteLinks {
		return n, fmt.Errorf("%w: at most %d links", ErrInvalid, MaxNoteLinks)
	}
	links := make([]Link, 0, len(n.Links))
	for _, l := range n.Links {
		l.URL, l.Title = strings.TrimSpace(l.URL), strings.TrimSpace(l.Title)
		if err := checkURL(l.URL); err != nil {
			return n, err
		}
		if utf8.RuneCountInString(l.Title) > maxLinkTitle {
			return n, fmt.Errorf("%w: a link title is at most %d characters", ErrInvalid, maxLinkTitle)
		}
		links = append(links, l)
	}
	n.Links = links
	return n, nil
}

// checkURL accepts absolute http(s) URLs only (links are shown as anchors: no javascript: and the like).
func checkURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(s) > maxLinkURL {
		return fmt.Errorf("%w: links must be absolute http(s) URLs up to %d characters", ErrInvalid, maxLinkURL)
	}
	return nil
}

// AddNote writes a note on an issue as the actor (person or agent) and records issue.note.
func (s *Service) AddNote(ctx context.Context, actor activity.Actor, issueID int64, in NewNote) (Note, error) {
	var out Note
	if err := validActor(actor); err != nil {
		return out, err
	}
	in, err := cleanNote(in)
	if err != nil {
		return out, err
	}
	lj, _ := json.Marshal(in.Links)
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now()
		is, err := loadIssue(ctx, tx, issueID)
		if err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO issue_notes (issue_id, kind, author_type, author_id, author_name, body,
			confidence, links, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, issueID, in.Kind, string(actor.Type),
			*actor.ID, actor.Name, in.Body, in.Confidence, string(lj), ms(now)).Scan(&id); err != nil {
			return err
		}
		out = Note{ID: id, IssueID: issueID, Kind: in.Kind, AuthorType: actor.Type, AuthorID: *actor.ID, AuthorName: actor.Name,
			Body: in.Body, Confidence: in.Confidence, Links: in.Links, CreatedAt: now.UTC()}
		d := map[string]any{"note_id": id, "kind": in.Kind, "length": utf8.RuneCountInString(in.Body)}
		if in.Confidence != nil {
			d["confidence"] = *in.Confidence
		}
		return record(ctx, tx, now, actor, "issue.note", is, d)
	})
	if err != nil {
		return Note{}, err
	}
	return out, nil
}

// ListNotes returns an issue's notes oldest first with rating totals. viewerUserID > 0 fills MyRating.
func (s *Service) ListNotes(ctx context.Context, issueID, viewerUserID int64) ([]Note, error) {
	if _, err := loadIssue(ctx, s.db.Read(), issueID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT n.id, n.kind, n.author_type, n.author_id, n.author_name, n.body,
		n.confidence, n.links, n.created_at,
		(SELECT count(*) FROM issue_note_ratings r WHERE r.note_id = n.id AND r.rating = 1),
		(SELECT count(*) FROM issue_note_ratings r WHERE r.note_id = n.id AND r.rating = -1),
		coalesce((SELECT r.rating FROM issue_note_ratings r WHERE r.note_id = n.id AND r.user_id = ?), 0)
		FROM issue_notes n WHERE n.issue_id = ? ORDER BY n.created_at, n.id`, viewerUserID, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		n := Note{IssueID: issueID}
		var typ, links string
		var conf sql.NullFloat64
		var created int64
		if err := rows.Scan(&n.ID, &n.Kind, &typ, &n.AuthorID, &n.AuthorName, &n.Body, &conf, &links, &created,
			&n.Helpful, &n.Unhelpful, &n.MyRating); err != nil {
			return nil, err
		}
		n.AuthorType = activity.ActorType(typ)
		if conf.Valid {
			c := conf.Float64
			n.Confidence = &c
		}
		_ = json.Unmarshal([]byte(links), &n.Links)
		if n.Links == nil {
			n.Links = []Link{}
		}
		n.CreatedAt = fromMS(created)
		out = append(out, n)
	}
	return out, rows.Err()
}

// RateNote sets the acting person's rating of a note: +1 helpful, -1 not helpful, 0 removes it. Only people
// rate (agents rating notes would grade their own work). false = nothing changed.
func (s *Service) RateNote(ctx context.Context, actor activity.Actor, noteID int64, rating int) (bool, error) {
	if err := validActor(actor); err != nil {
		return false, err
	}
	if actor.Type != activity.ActorUser {
		return false, fmt.Errorf("%w: only people rate notes", ErrForbidden)
	}
	if rating < -1 || rating > 1 {
		return false, fmt.Errorf("%w: rating is 1, -1 or 0", ErrInvalid)
	}
	var changed bool
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		changed = false
		now := s.clock.Now()
		var issueID int64
		err := tx.QueryRowContext(ctx, `SELECT issue_id FROM issue_notes WHERE id = ?`, noteID).Scan(&issueID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: note %d", ErrNotFound, noteID)
		}
		if err != nil {
			return err
		}
		is, err := loadIssue(ctx, tx, issueID)
		if err != nil {
			return err
		}
		var res sql.Result
		if rating == 0 {
			res, err = tx.ExecContext(ctx, `DELETE FROM issue_note_ratings WHERE note_id = ? AND user_id = ?`, noteID, *actor.ID)
		} else {
			res, err = tx.ExecContext(ctx, `INSERT INTO issue_note_ratings (note_id, user_id, rating, created_at) VALUES (?, ?, ?, ?)
				ON CONFLICT (note_id, user_id) DO UPDATE SET rating = excluded.rating, created_at = excluded.created_at
				WHERE rating <> excluded.rating`, noteID, *actor.ID, rating, ms(now))
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		changed = true
		return record(ctx, tx, now, actor, "issue.note_rate", is, map[string]any{"note_id": noteID, "rating": rating})
	})
	return changed, err
}
