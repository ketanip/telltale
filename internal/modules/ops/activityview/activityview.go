// Package activityview reads the activity log (D18; task 5.3): the org-wide Activity log with filters,
// per-target timelines (an issue's history), the per-agent view, and streaming CSV/JSON export.
// Writing entries is package internal/platform/activity; this package only reads (and records the
// activity.export entry an export is, D18).
//
// # Queries and indexes (migration 0007)
//
// Every list is newest first by (created_at, id) with a keyset cursor, served in order by one of the
// activity_log indexes, all of which end in created_at (rowid implicit), so no list sorts. Each query is
// driven by exactly one index, picked from the filters in this order (most selective first):
//
//	target (target_type, target_id)  -> activity_log_target
//	actor (actor_type, actor_id)     -> activity_log_actor
//	project                          -> activity_log_project (partial, project_id NOT NULL)
//	exact action                     -> activity_log_action
//	actor type                       -> activity_log_actor_type
//	none                             -> activity_log_created
//
// The other filters are applied to the rows the driving index returns, written so the planner cannot use
// their indexes ("col + 0", col concatenated with an empty string): two equality-plus-created_at indexes would each be "ordered", but a
// planner switching between them after ANALYZE makes plans unpredictable, and a prefix action filter
// (issue.) is a range on action that would force a sort. TestQueryPlans pins every plan.
//
// Org-wide lists need both time bounds (spec section 3.8: with only a lower bound the planner may scan);
// a target timeline does not, since its index prefix is an equality on one target.
package activityview

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Limits.
const (
	DefaultLimit = 50
	MaxLimit     = 500
	exportPage   = 500
	// MaxRange is the longest org-wide time range one list may ask for.
	MaxRange = 366 * 24 * time.Hour
)

// Errors.
var (
	ErrInvalid = errors.New("activityview: invalid filter")
	ErrCursor  = errors.New("activityview: invalid cursor")
)

// DB is the database the service needs; *db.DB satisfies it.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// Filter selects activity entries. Zero fields do not filter.
type Filter struct {
	ActorType activity.ActorType // user | agent | system
	ActorID   int64              // users.id or tokens.id; needs ActorType user or agent
	// Action is exact ("issue.resolve") or, ending in ".", a prefix ("issue.").
	Action     string
	ProjectID  int64
	TargetType string
	TargetID   int64 // needs TargetType
	// From and To bound created_at to [From, To). Both are required unless the filter names a target.
	From, To time.Time
}

// Entry is one activity_log row.
type Entry struct {
	ID         int64           `json:"id"`
	CreatedAt  time.Time       `json:"created_at"`
	ActorType  string          `json:"actor_type"`
	ActorID    *int64          `json:"actor_id"`
	ActorName  string          `json:"actor_name"`
	Via        string          `json:"via,omitempty"`
	TrustLevel string          `json:"trust_level,omitempty"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   *int64          `json:"target_id"`
	ProjectID  *int64          `json:"project_id"`
	Details    json.RawMessage `json:"details"`
}

// IsAgent reports whether the entry was made by an agent (D18: always shown as agent).
func (e Entry) IsAgent() bool { return e.ActorType == string(activity.ActorAgent) }

// Page is one page of entries, newest first. Next is the cursor for the following page ("" at the end).
type Page struct {
	Entries []Entry `json:"entries"`
	Next    string  `json:"next,omitempty"`
}

// Service reads the activity log.
type Service struct {
	db    DB
	clock clock.Clock
}

// New returns a Service on d; clk nil means the system clock.
func New(d DB, clk clock.Clock) *Service {
	if clk == nil {
		clk = clock.System{}
	}
	return &Service{db: d, clock: clk}
}

// List returns one page of the org-wide log matching f (both time bounds required unless f names a
// target). limit <= 0 means DefaultLimit; it is capped at MaxLimit. cursor is a Page.Next or "".
func (s *Service) List(ctx context.Context, f Filter, limit int, cursor string) (Page, error) {
	c, err := decodeCursor(cursor)
	if err != nil {
		return Page{}, err
	}
	return s.page(ctx, f, limit, c)
}

// Timeline is the history of one target (an issue's timeline: target "issue"), newest first, with no
// time bounds needed.
func (s *Service) Timeline(ctx context.Context, targetType string, targetID int64, limit int, cursor string) (Page, error) {
	if targetType == "" || targetID == 0 {
		return Page{}, fmt.Errorf("%w: timeline needs a target type and id", ErrInvalid)
	}
	return s.List(ctx, Filter{TargetType: targetType, TargetID: targetID}, limit, cursor)
}

// AgentActivity is the per-agent view: everything agent token tokenID did in [from, to).
func (s *Service) AgentActivity(ctx context.Context, tokenID int64, from, to time.Time, limit int, cursor string) (Page, error) {
	if tokenID == 0 {
		return Page{}, fmt.Errorf("%w: agent view needs a token id", ErrInvalid)
	}
	return s.List(ctx, Filter{ActorType: activity.ActorAgent, ActorID: tokenID, From: from, To: to}, limit, cursor)
}

type cursorKey struct{ at, id int64 }

func (s *Service) page(ctx context.Context, f Filter, limit int, c *cursorKey) (Page, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	q, args, err := build(f, c, limit+1)
	if err != nil {
		return Page{}, err
	}
	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return Page{}, fmt.Errorf("activity list: %w", err)
	}
	defer rows.Close()
	out := Page{Entries: make([]Entry, 0, min(limit, 64))}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return Page{}, err
		}
		out.Entries = append(out.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return Page{}, err
	}
	if len(out.Entries) > limit {
		out.Entries = out.Entries[:limit]
		last := out.Entries[limit-1]
		out.Next = encodeCursor(cursorKey{at: last.CreatedAt.UnixMilli(), id: last.ID})
	}
	return out, nil
}

const columns = `id, created_at, actor_type, actor_id, actor_name, via, trust_level, action, target_type, target_id,
	project_id, details`

type driver int

const (
	byCreated driver = iota
	byTarget
	byActor
	byProject
	byAction
	byActorType
)

func (f Filter) validate() error {
	switch f.ActorType {
	case "", activity.ActorUser, activity.ActorAgent, activity.ActorSystem:
	default:
		return fmt.Errorf("%w: actor type must be user, agent or system", ErrInvalid)
	}
	if f.ActorID != 0 && f.ActorType != activity.ActorUser && f.ActorType != activity.ActorAgent {
		return fmt.Errorf("%w: an actor id needs actor type user or agent", ErrInvalid)
	}
	if f.TargetID != 0 && f.TargetType == "" {
		return fmt.Errorf("%w: a target id needs a target type", ErrInvalid)
	}
	if a := f.Action; a != "" && (len(a) > 64 || strings.Trim(a, "abcdefghijklmnopqrstuvwxyz0123456789_.") != "") {
		return fmt.Errorf("%w: action must be dotted lower case", ErrInvalid)
	}
	hasTarget := f.TargetType != "" && f.TargetID != 0
	if !hasTarget || !f.From.IsZero() || !f.To.IsZero() {
		if f.From.IsZero() || f.To.IsZero() {
			return fmt.Errorf("%w: org-wide queries need both from and to", ErrInvalid)
		}
		if !f.From.Before(f.To) {
			return fmt.Errorf("%w: from must be before to", ErrInvalid)
		}
		if !hasTarget && f.To.Sub(f.From) > MaxRange {
			return fmt.Errorf("%w: time range longer than %d days", ErrInvalid, int(MaxRange.Hours()/24))
		}
	}
	return nil
}

func (f Filter) driver() driver {
	switch {
	case f.TargetType != "" && f.TargetID != 0:
		return byTarget
	case f.ActorID != 0:
		return byActor
	case f.ProjectID != 0:
		return byProject
	case f.Action != "" && !strings.HasSuffix(f.Action, "."):
		return byAction
	case f.ActorType != "":
		return byActorType
	default:
		return byCreated
	}
}

// build returns the page query. Filter columns that are not the driving index's are written as
// expressions ("col + 0", col concatenated with an empty string) so only the driving index can be used; see the package comment.
func build(f Filter, c *cursorKey, limit int) (string, []any, error) {
	if err := f.validate(); err != nil {
		return "", nil, err
	}
	d := f.driver()
	var where []string
	var args []any
	add := func(cond string, a ...any) { where = append(where, cond); args = append(args, a...) }
	col := func(name string, mine bool, text bool) string {
		switch {
		case mine:
			return name
		case text:
			return name + " || ''"
		default:
			return name + " + 0"
		}
	}

	if f.TargetType != "" {
		add(col("target_type", d == byTarget, true)+" = ?", f.TargetType)
		if f.TargetID != 0 {
			add(col("target_id", d == byTarget, false)+" = ?", f.TargetID)
		}
	}
	if f.ActorType != "" {
		add(col("actor_type", d == byActor || d == byActorType, true)+" = ?", string(f.ActorType))
	}
	if f.ActorID != 0 {
		add(col("actor_id", d == byActor, false)+" = ?", f.ActorID)
	}
	if f.ProjectID != 0 {
		add(col("project_id", d == byProject, false)+" = ?", f.ProjectID)
	}
	if f.Action != "" {
		if strings.HasSuffix(f.Action, ".") {
			// Prefix: a range on the expression (never the action index, which would need a sort).
			add("action || '' >= ? AND action || '' < ?", f.Action, f.Action[:len(f.Action)-1]+"/") // '/' follows '.'
		} else {
			add(col("action", d == byAction, true)+" = ?", f.Action)
		}
	}
	// The time range and the keyset cursor become one inclusive BETWEEN on created_at (milliseconds,
	// so [From, To) is From .. To-1), plus a residual tie-break on id for rows sharing the cursor's
	// millisecond. Written as ">= AND <" or as a row-value comparison, SQLite (3.54) prefers
	// activity_log_actor_type over activity_log_actor for "ORDER BY ... LIMIT" pages of one actor;
	// BETWEEN gives it the estimate that picks the longer equality prefix. TestQueryPlans pins this.
	lo, hi := int64(math.MinInt64), int64(math.MaxInt64)
	if !f.From.IsZero() {
		lo, hi = f.From.UnixMilli(), f.To.UnixMilli()-1
	}
	if c != nil {
		hi = min(hi, c.at)
	}
	if lo != math.MinInt64 || c != nil {
		add("created_at BETWEEN ? AND ?", lo, hi)
	}
	if c != nil {
		add("(created_at < ? OR id < ?)", c.at, c.id)
	}
	q := "SELECT " + columns + " FROM activity_log"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, limit)
	return q, args, nil
}

type scanner interface{ Scan(dest ...any) error }

func scan(r scanner) (Entry, error) {
	var e Entry
	var at int64
	var actorID, targetID, projectID sql.NullInt64
	var via, trust sql.NullString
	var details string
	if err := r.Scan(&e.ID, &at, &e.ActorType, &actorID, &e.ActorName, &via, &trust, &e.Action, &e.TargetType,
		&targetID, &projectID, &details); err != nil {
		return Entry{}, err
	}
	e.CreatedAt = time.UnixMilli(at).UTC()
	e.ActorID, e.TargetID, e.ProjectID = idPtr(actorID), idPtr(targetID), idPtr(projectID)
	e.Via, e.TrustLevel = via.String, trust.String
	e.Details = json.RawMessage(details)
	return e, nil
}

func idPtr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

// Cursors are opaque: base64url("<created_at ms>.<id>").
func encodeCursor(c cursorKey) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.at, 10) + "." + strconv.FormatInt(c.id, 10)))
}

func decodeCursor(s string) (*cursorKey, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, ErrCursor
	}
	a, b, ok := strings.Cut(string(raw), ".")
	if !ok {
		return nil, ErrCursor
	}
	at, err1 := strconv.ParseInt(a, 10, 64)
	id, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || id <= 0 {
		return nil, ErrCursor
	}
	return &cursorKey{at: at, id: id}, nil
}
