package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Errors. Callers map them to HTTP/MCP codes.
var (
	ErrNotFound       = errors.New("workflow: not found")
	ErrInvalid        = errors.New("workflow: invalid request")
	ErrForbidden      = errors.New("workflow: not allowed")
	ErrAgentForbidden = errors.New("workflow: agents may not do this (D16)")
	ErrConflict       = errors.New("workflow: conflict")
)

// MaxBulk is the most issues one bulk call changes.
const MaxBulk = 1000

// DefaultChunk is the number of events moved or deleted per transaction.
const DefaultChunk = 1000

// CacheInvalidator is the errortracker Store's cache port: (*sqlitestore.Store).Invalidate. It is called
// after merges and deletes of issues.
type CacheInvalidator interface{ Invalidate() }

// ProjectInvalidator tells the projects resolver cache that a project's settings changed:
// (*projects.KeyResolver).InvalidateProject.
type ProjectInvalidator interface{ InvalidateProject(projectID int64) }

// UserChecker reports whether a user id exists and may be assigned issues (identity module). Optional.
type UserChecker interface {
	UserExists(ctx context.Context, userID int64) (bool, error)
}

// Deps are the ports of a Service. All are optional.
type Deps struct {
	Cache     CacheInvalidator
	Projects  ProjectInvalidator
	Users     UserChecker
	Publisher eventbus.Publisher // IssueUnsnoozed events of ExpireSnoozes
	Logger    *slog.Logger
	// ChunkSize is the events moved or deleted per transaction; 0 = DefaultChunk.
	ChunkSize int
}

// Service is the issue workflow.
type Service struct {
	db    *db.DB
	clock clock.Clock
	deps  Deps
	log   *slog.Logger
	chunk int
}

// New returns a Service on d.
func New(d *db.DB, clk clock.Clock, deps Deps) *Service {
	if clk == nil {
		clk = clock.System{}
	}
	s := &Service{db: d, clock: clk, deps: deps, log: deps.Logger, chunk: deps.ChunkSize}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.chunk <= 0 {
		s.chunk = DefaultChunk
	}
	return s
}

// CanDiscard reports whether the actor may discard future events of an issue (D16: never an agent).
func CanDiscard(a activity.Actor) bool { return !a.IsAgent() }

// CanDelete reports whether the actor may delete an issue (D16: never an agent).
func CanDelete(a activity.Actor) bool { return !a.IsAgent() }

func (s *Service) validActor(a activity.Actor) error {
	if err := a.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// issueRow is the part of an issue the workflow reads.
type issueRow struct {
	id, project, shortID int64
	title, status        string
	resolution           sql.NullString
	resolvedIn           sql.NullInt64
	assignee             sql.NullInt64
	ignoreUntil          sql.NullInt64
	ignoreTimes          sql.NullInt64
	ignoreUsers          sql.NullInt64
	timesSeen, userCount int64
	firstSeen, lastSeen  int64
	firstRelease         sql.NullInt64
}

const issueSelect = `SELECT id, project_id, short_id, title, status, resolution, resolved_in_release_id, assignee_user_id,
	ignore_until, ignore_until_times_seen, ignore_until_user_count, times_seen, user_count, first_seen, last_seen,
	first_release_id FROM issues WHERE id = ?`

func loadIssue(ctx context.Context, tx *sql.Tx, id int64) (issueRow, error) {
	var r issueRow
	err := tx.QueryRowContext(ctx, issueSelect, id).Scan(&r.id, &r.project, &r.shortID, &r.title, &r.status, &r.resolution,
		&r.resolvedIn, &r.assignee, &r.ignoreUntil, &r.ignoreTimes, &r.ignoreUsers, &r.timesSeen, &r.userCount,
		&r.firstSeen, &r.lastSeen, &r.firstRelease)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%w: issue %d", ErrNotFound, id)
	}
	return r, err
}

// record writes an issue-scoped activity entry.
func record(ctx context.Context, tx bun.Tx, now int64, a activity.Actor, action string, is issueRow, details map[string]any) error {
	return activity.Record(ctx, tx, time.UnixMilli(now).UTC(), a, activity.Entry{
		Action: action, TargetType: "issue", TargetID: is.id, ProjectID: is.project, Details: details})
}

// BulkResult says which issues a call changed and which were already in the requested state.
type BulkResult struct {
	Changed []int64
	Skipped []int64
}

func cleanIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 || len(ids) > MaxBulk {
		return nil, fmt.Errorf("%w: give 1 to %d issue ids", ErrInvalid, MaxBulk)
	}
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, fmt.Errorf("%w: bad issue id %d", ErrInvalid, id)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}

// each runs fn for every issue in one transaction. fn reports whether it changed the issue (and wrote the
// activity entry); an error rolls everything back.
func (s *Service) each(ctx context.Context, actor activity.Actor, ids []int64,
	fn func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error)) (BulkResult, error) {
	var res BulkResult
	if err := s.validActor(actor); err != nil {
		return res, err
	}
	ids, err := cleanIDs(ids)
	if err != nil {
		return res, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res = BulkResult{}
		now := s.clock.Now().UnixMilli()
		for _, id := range ids {
			is, err := loadIssue(ctx, tx.Tx, id)
			if err != nil {
				return err
			}
			changed, err := fn(ctx, tx, now, is)
			if err != nil {
				return err
			}
			if changed {
				res.Changed = append(res.Changed, id)
			} else {
				res.Skipped = append(res.Skipped, id)
			}
		}
		return nil
	})
	if err != nil {
		return BulkResult{}, err
	}
	return res, nil
}

func (s *Service) one(ctx context.Context, actor activity.Actor, id int64,
	fn func(ctx context.Context, tx bun.Tx, now int64, is issueRow) (bool, error)) (bool, error) {
	r, err := s.each(ctx, actor, []int64{id}, fn)
	return len(r.Changed) == 1, err
}

func (s *Service) invalidateCache() {
	if s.deps.Cache != nil {
		s.deps.Cache.Invalidate()
	}
}
