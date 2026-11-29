package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

// ErrInvalid is returned for an empty or malformed request.
var ErrInvalid = errors.New("retention: invalid request")

// MaxIdentifiers is the most identifiers one request may carry.
const MaxIdentifiers = 20

// Subject names an end user by the identifiers the requester knows: ids, e-mail addresses, usernames or IP
// addresses, in any mix. Each is hashed in every form (id:, email:, username:, ip:), because the request
// does not say which field the SDK filled (schema spec 5.3).
type Subject struct {
	Identifiers []string
}

// Hashes returns the distinct user hashes of the subject.
func (s Subject) Hashes() ([]int64, error) {
	if len(s.Identifiers) == 0 || len(s.Identifiers) > MaxIdentifiers {
		return nil, fmt.Errorf("%w: give 1 to %d identifiers", ErrInvalid, MaxIdentifiers)
	}
	seen := map[int64]bool{}
	var out []int64
	for _, id := range s.Identifiers {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("%w: empty identifier", ErrInvalid)
		}
		for _, form := range []string{"id:", "email:", "username:", "ip:"} {
			h := errortracker.UserHash(form + id)
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	return out, nil
}

// Eraser exports and erases the data of end users (D26).
type Eraser struct {
	db    *db.DB
	clock clock.Clock
	chunk int
}

// NewEraser returns an Eraser. chunk is the rows handled per transaction (0 = DefaultChunk).
func NewEraser(d *db.DB, clk clock.Clock, chunk int) *Eraser {
	if clk == nil {
		clk = clock.System{}
	}
	if chunk <= 0 {
		chunk = DefaultChunk
	}
	return &Eraser{db: d, clock: clk, chunk: chunk}
}

// ExportRecord is one line of the export (NDJSON): the event's columns and its full payload as stored
// (scrubbed, decompressed JSON).
type ExportRecord struct {
	EventID    string          `json:"event_id"` // 32 hex
	ProjectID  int64           `json:"project_id"`
	IssueID    int64           `json:"issue_id"`
	ReceivedAt time.Time       `json:"received_at"`
	OccurredAt time.Time       `json:"occurred_at"`
	Level      string          `json:"level"`
	Title      string          `json:"title"`
	Payload    json.RawMessage `json:"payload"`
}

// ExportResult is what an export did.
type ExportResult struct {
	Events int64
}

// Export streams the subject's events across all projects to w as NDJSON (one ExportRecord per line, by
// event id), reading in pages so memory stays small and no read transaction stays open, then records one
// "user.export" entry with the count (never the identifiers). If writing fails part-way the entry is still
// written, with complete=false, and the error is returned.
func (e *Eraser) Export(ctx context.Context, actor activity.Actor, s Subject, w io.Writer) (ExportResult, error) {
	var res ExportResult
	if err := actor.Validate(); err != nil {
		return res, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	hashes, err := s.Hashes()
	if err != nil {
		return res, err
	}
	enc := json.NewEncoder(w)
	var runErr error
loop:
	for _, h := range hashes {
		var after int64
		for {
			rows, err := e.db.Read().QueryContext(ctx, `SELECT id, hex(event_id), project_id, issue_id, received_at, occurred_at, level, title, payload
				FROM events WHERE user_hash = ? AND id > ? ORDER BY id LIMIT ?`, h, after, e.chunk)
			if err != nil {
				runErr = err
				break loop
			}
			n := 0
			for rows.Next() {
				var r ExportRecord
				var id, recv, occ int64
				var comp []byte
				if err := rows.Scan(&id, &r.EventID, &r.ProjectID, &r.IssueID, &recv, &occ, &r.Level, &r.Title, &comp); err != nil {
					runErr = err
					break
				}
				raw, err := errortracker.DecodePayload(comp)
				if err != nil {
					runErr = fmt.Errorf("event %d: %w", id, err)
					break
				}
				r.EventID = strings.ToLower(r.EventID)
				r.ReceivedAt, r.OccurredAt = time.UnixMilli(recv).UTC(), time.UnixMilli(occ).UTC()
				r.Payload = raw
				if err := enc.Encode(&r); err != nil {
					runErr = err
					break
				}
				after = id
				n++
				res.Events++
			}
			if err := rows.Close(); err != nil && runErr == nil {
				runErr = err
			}
			if err := rows.Err(); err != nil && runErr == nil {
				runErr = err
			}
			if runErr != nil {
				break loop
			}
			if n < e.chunk {
				break
			}
			if err := ctx.Err(); err != nil {
				runErr = err
				break loop
			}
		}
	}
	now := e.clock.Now()
	logErr := e.db.Write(context.WithoutCancel(ctx), func(ctx context.Context, tx bun.Tx) error {
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "user.export", TargetType: "org",
			Details: map[string]any{"events": res.Events, "identifiers": len(s.Identifiers), "complete": runErr == nil}})
	})
	return res, errors.Join(runErr, logErr)
}

// EraseResult is what an erasure did.
type EraseResult struct {
	EventsDeleted     int64
	IssueUsersDeleted int64
	IssuesAdjusted    int64 // distinct issues whose user_count was lowered
}

// Erase deletes the subject's events and affected-user rows across all projects, in chunks (one
// transaction each), and lowers issues.user_count for every issue the user was counted in. times_seen
// stays (a count, not personal data). One "user.erase" entry is written at the end with the counts, never
// the identifiers. Custom tags an app fills with personal data are not found (schema spec 3.5).
func (e *Eraser) Erase(ctx context.Context, actor activity.Actor, s Subject) (EraseResult, error) {
	var res EraseResult
	if err := actor.Validate(); err != nil {
		return res, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	hashes, err := s.Hashes()
	if err != nil {
		return res, err
	}
	adjusted := map[int64]bool{}
	for _, h := range hashes {
		for {
			var n int64
			err := e.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
				r, err := tx.Tx.ExecContext(ctx, `DELETE FROM events WHERE id IN (SELECT id FROM events WHERE user_hash = ? LIMIT ?)`, h, e.chunk)
				if err != nil {
					return err
				}
				n, _ = r.RowsAffected()
				return nil
			})
			if err != nil {
				return res, err
			}
			res.EventsDeleted += n
			if n < int64(e.chunk) {
				break
			}
		}
		for {
			var ids []int64
			err := e.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
				ids = ids[:0]
				rows, err := tx.Tx.QueryContext(ctx, `DELETE FROM issue_users WHERE user_hash = ? AND issue_id IN
					(SELECT issue_id FROM issue_users WHERE user_hash = ? LIMIT ?) RETURNING issue_id`, h, h, e.chunk)
				if err != nil {
					return err
				}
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
					if _, err := tx.Tx.ExecContext(ctx, `UPDATE issues SET user_count = max(user_count - 1, 0) WHERE id = ?`, id); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return res, err
			}
			res.IssueUsersDeleted += int64(len(ids))
			for _, id := range ids {
				adjusted[id] = true
			}
			if len(ids) < e.chunk {
				break
			}
		}
	}
	res.IssuesAdjusted = int64(len(adjusted))
	now := e.clock.Now()
	err = e.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "user.erase", TargetType: "org",
			Details: map[string]any{"events_deleted": res.EventsDeleted, "issue_users_deleted": res.IssueUsersDeleted,
				"issues_adjusted": res.IssuesAdjusted, "identifiers": len(s.Identifiers)}})
	})
	return res, err
}
