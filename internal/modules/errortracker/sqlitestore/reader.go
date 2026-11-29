package sqlitestore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/platform/db"
)

func init() {
	errortracker.ReaderDrivers.Register(db.Engine, func(cfg errortracker.ReaderConfig) (errortracker.IssueReader, error) {
		d, ok := cfg.DB.(*db.DB)
		if !ok || d == nil {
			return nil, fmt.Errorf("sqlitestore: ReaderConfig.DB must be a *db.DB, got %T", cfg.DB)
		}
		return NewReader(d), nil
	})
}

// Reader is the SQLite errortracker.IssueReader. Every query runs on the read pool and uses an index of
// migrations 0004/0005: issues by primary key, issues_project_short_id, issue_redirects' primary key,
// events_issue_occurred (event list and latest event, keyset (occurred_at, id) descending) and
// events_project_event_id (one event).
type Reader struct {
	q bun.IDB
}

// NewReader returns a Reader on d's read pool. Prefer opening it through errortracker.ReaderDrivers.
func NewReader(d *db.DB) *Reader { return &Reader{q: d.Read()} }

const issueDetailSelect = `SELECT i.id, i.project_id, p.slug, i.short_id, i.type, i.title, i.culprit, i.level, i.platform,
	i.metadata, i.status, coalesce(i.resolution, ''), coalesce(rr.version, ''), i.resolved_at, i.regressed_at,
	i.first_seen, i.last_seen, i.times_seen, i.user_count, coalesce(fr.version, ''), coalesce(i.assignee_user_id, 0),
	i.ignore_until, coalesce(i.ignore_until_times_seen, 0), coalesce(i.ignore_until_user_count, 0), i.updated_at
	FROM issues AS i
	JOIN projects AS p ON p.id = i.project_id
	LEFT JOIN releases AS rr ON rr.id = i.resolved_in_release_id
	LEFT JOIN releases AS fr ON fr.id = i.first_release_id`

func msTime(v int64) time.Time { return time.UnixMilli(v).UTC() }

func msPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := msTime(v.Int64)
	return &t
}

func scanIssueDetail(row *sql.Row) (errortracker.IssueDetail, error) {
	var i errortracker.IssueDetail
	var meta string
	var resolvedAt, regressedAt, ignoreUntil sql.NullInt64
	var first, last, updated int64
	err := row.Scan(&i.ID, &i.ProjectID, &i.ProjectSlug, &i.ShortID, &i.Type, &i.Title, &i.Culprit, &i.Level, &i.Platform,
		&meta, &i.Status, &i.Resolution, &i.ResolvedInRelease, &resolvedAt, &regressedAt,
		&first, &last, &i.TimesSeen, &i.UserCount, &i.FirstRelease, &i.AssigneeUserID,
		&ignoreUntil, &i.IgnoreUntilTimesSeen, &i.IgnoreUntilUserCount, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return errortracker.IssueDetail{}, errortracker.ErrNotFound
	}
	if err != nil {
		return errortracker.IssueDetail{}, err
	}
	i.Metadata = json.RawMessage(meta)
	i.ResolvedAt, i.RegressedAt, i.IgnoreUntil = msPtr(resolvedAt), msPtr(regressedAt), msPtr(ignoreUntil)
	i.FirstSeen, i.LastSeen, i.UpdatedAt = msTime(first), msTime(last), msTime(updated)
	return i, nil
}

// Issue implements errortracker.IssueReader.
func (r *Reader) Issue(ctx context.Context, id int64) (errortracker.IssueDetail, error) {
	return scanIssueDetail(r.q.QueryRowContext(ctx, issueDetailSelect+` WHERE i.id = ?`, id))
}

// IssueByShortID implements errortracker.IssueReader: issues_project_short_id first, then the redirect left
// by a merge (issue_redirects primary key).
func (r *Reader) IssueByShortID(ctx context.Context, projectSlug string, shortID int64) (errortracker.IssueDetail, bool, error) {
	iss, err := scanIssueDetail(r.q.QueryRowContext(ctx, issueDetailSelect+`
		WHERE i.project_id = (SELECT id FROM projects WHERE slug = ?) AND i.short_id = ?`, projectSlug, shortID))
	if !errors.Is(err, errortracker.ErrNotFound) {
		return iss, false, err
	}
	var target int64
	err = r.q.QueryRowContext(ctx, `SELECT issue_id FROM issue_redirects
		WHERE project_id = (SELECT id FROM projects WHERE slug = ?) AND short_id = ?`, projectSlug, shortID).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return errortracker.IssueDetail{}, false, errortracker.ErrNotFound
	}
	if err != nil {
		return errortracker.IssueDetail{}, false, err
	}
	iss, err = r.Issue(ctx, target)
	return iss, err == nil, err
}

const eventSelect = `SELECT e.id, e.event_id, e.issue_id, e.project_id, e.received_at, e.occurred_at, e.level, e.platform,
	coalesce(rel.version, ''), coalesce(env.name, ''), e.handled, e.title, e.culprit, e.payload_size`

const eventFrom = ` FROM events AS e
	LEFT JOIN releases AS rel ON rel.id = e.release_id
	LEFT JOIN environments AS env ON env.id = e.environment_id`

type rowScanner interface{ Scan(dest ...any) error }

func scanEventSummary(s rowScanner, extra ...any) (int64, errortracker.EventSummary, error) {
	var e errortracker.EventSummary
	var rowID, received, occurred int64
	var eid []byte
	var handled int
	dest := append([]any{&rowID, &eid, &e.IssueID, &e.ProjectID, &received, &occurred, &e.Level, &e.Platform,
		&e.Release, &e.Environment, &handled, &e.Title, &e.Culprit, &e.PayloadSize}, extra...)
	if err := s.Scan(dest...); err != nil {
		return 0, e, err
	}
	e.EventID = hex.EncodeToString(eid)
	e.ReceivedAt, e.OccurredAt = msTime(received), msTime(occurred)
	e.Handled = handled == 1
	return rowID, e, nil
}

// Events implements errortracker.IssueReader with a keyset on events_issue_occurred: the index ends in the
// rowid, so (occurred_at, id) < (?, ?) descending needs no sort step.
func (r *Reader) Events(ctx context.Context, issueID int64, limit int, cursor string) (errortracker.EventPage, error) {
	if limit <= 0 {
		limit = errortracker.DefaultEventLimit
	}
	limit = min(limit, errortracker.MaxEventLimit)
	q := eventSelect + eventFrom + ` WHERE e.issue_id = ?`
	args := []any{issueID}
	if cursor != "" {
		at, id, err := decodeEventCursor(cursor)
		if err != nil {
			return errortracker.EventPage{}, err
		}
		q += ` AND (e.occurred_at, e.id) < (?, ?)`
		args = append(args, at, id)
	}
	q += ` ORDER BY e.occurred_at DESC, e.id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := r.q.QueryContext(ctx, q, args...)
	if err != nil {
		return errortracker.EventPage{}, err
	}
	defer rows.Close()
	var page errortracker.EventPage
	var lastID int64
	for rows.Next() {
		id, e, err := scanEventSummary(rows)
		if err != nil {
			return errortracker.EventPage{}, err
		}
		if len(page.Events) == limit {
			last := page.Events[len(page.Events)-1]
			page.Next = encodeEventCursor(last.OccurredAt.UnixMilli(), lastID)
			break
		}
		page.Events = append(page.Events, e)
		lastID = id
	}
	return page, rows.Err()
}

func (r *Reader) eventDetail(row *sql.Row) (errortracker.EventDetail, error) {
	var blob []byte
	var format int
	_, sum, err := scanEventSummary(row, &format, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return errortracker.EventDetail{}, errortracker.ErrNotFound
	}
	if err != nil {
		return errortracker.EventDetail{}, err
	}
	if format != 1 {
		return errortracker.EventDetail{}, fmt.Errorf("sqlitestore: event %s: unknown payload format %d", sum.EventID, format)
	}
	raw, err := errortracker.DecodePayload(blob)
	if err != nil {
		return errortracker.EventDetail{}, fmt.Errorf("sqlitestore: event %s: %w", sum.EventID, err)
	}
	return errortracker.EventDetail{EventSummary: sum, Payload: json.RawMessage(raw)}, nil
}

// Event implements errortracker.IssueReader (events_project_event_id, with the issue's project).
func (r *Reader) Event(ctx context.Context, issueID int64, eventID string) (errortracker.EventDetail, error) {
	eid, err := hex.DecodeString(strings.ReplaceAll(strings.ToLower(eventID), "-", ""))
	if err != nil || len(eid) != 16 {
		return errortracker.EventDetail{}, errortracker.ErrNotFound
	}
	return r.eventDetail(r.q.QueryRowContext(ctx, eventSelect+`, e.payload_format, e.payload`+eventFrom+`
		WHERE e.project_id = (SELECT project_id FROM issues WHERE id = ?) AND e.event_id = ? AND e.issue_id = ?`,
		issueID, eid, issueID))
}

// LatestEvent implements errortracker.IssueReader (events_issue_occurred, read backwards).
func (r *Reader) LatestEvent(ctx context.Context, issueID int64) (errortracker.EventDetail, error) {
	return r.eventDetail(r.q.QueryRowContext(ctx, eventSelect+`, e.payload_format, e.payload`+eventFrom+`
		WHERE e.issue_id = ? ORDER BY e.occurred_at DESC, e.id DESC LIMIT 1`, issueID))
}

// ProjectStats implements errortracker.IssueReader: unresolved counts from issues_project_status_last_seen
// (a covering range per project) and the newest last_seen of each project from the same index family.
func (r *Reader) ProjectStats(ctx context.Context) (map[int64]errortracker.ProjectStats, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT p.id,
		(SELECT count(*) FROM issues WHERE project_id = p.id AND status = 'unresolved'),
		(SELECT max(last_seen) FROM issues WHERE project_id = p.id AND status = 'unresolved'),
		(SELECT max(last_seen) FROM issues WHERE project_id = p.id AND status = 'resolved'),
		(SELECT max(last_seen) FROM issues WHERE project_id = p.id AND status = 'ignored')
		FROM projects AS p`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]errortracker.ProjectStats{}
	for rows.Next() {
		var id, n int64
		var a, b, c sql.NullInt64
		if err := rows.Scan(&id, &n, &a, &b, &c); err != nil {
			return nil, err
		}
		var last sql.NullInt64
		for _, v := range []sql.NullInt64{a, b, c} {
			if v.Valid && (!last.Valid || v.Int64 > last.Int64) {
				last = v
			}
		}
		if !last.Valid {
			continue
		}
		out[id] = errortracker.ProjectStats{Unresolved: n, LastSeen: msPtr(last)}
	}
	return out, rows.Err()
}

func encodeEventCursor(at, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at, 10) + "." + strconv.FormatInt(id, 10)))
}

func decodeEventCursor(s string) (int64, int64, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, 0, errortracker.ErrInvalidCursor
	}
	a, c, ok := strings.Cut(string(b), ".")
	if !ok {
		return 0, 0, errortracker.ErrInvalidCursor
	}
	at, err1 := strconv.ParseInt(a, 10, 64)
	id, err2 := strconv.ParseInt(c, 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, errortracker.ErrInvalidCursor
	}
	return at, id, nil
}
