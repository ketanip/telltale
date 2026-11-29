package agentwork

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Errors. Callers map them to HTTP/MCP codes.
var (
	ErrNotFound       = errors.New("agentwork: not found")
	ErrInvalid        = errors.New("agentwork: invalid request")
	ErrForbidden      = errors.New("agentwork: not allowed")
	ErrAgentForbidden = errors.New("agentwork: agents may not do this (D16)")
	ErrConflict       = errors.New("agentwork: conflict")
	// ErrClaimed: another holder has a live lease on the issue. Errors wrapping it are *ClaimedError.
	ErrClaimed = errors.New("agentwork: issue is claimed by someone else")
)

// ClaimedError is returned when an issue is held by someone else; it names the holder.
type ClaimedError struct{ Holder Claim }

func (e *ClaimedError) Error() string {
	return fmt.Sprintf("agentwork: issue is claimed by %s (%s) until %s", e.Holder.HolderName, e.Holder.HolderType,
		e.Holder.ExpiresAt.UTC().Format(time.RFC3339))
}

// Unwrap makes errors.Is(err, ErrClaimed) true.
func (e *ClaimedError) Unwrap() error { return ErrClaimed }

// DB is the database the service needs; *db.DB satisfies it.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// Resolver resolves an issue: (*workflow.Service).Resolve.
type Resolver interface {
	Resolve(ctx context.Context, actor activity.Actor, issueID int64, r workflow.Resolution) (bool, error)
}

// Deps are the service's ports. DB is required; Resolver is needed for resolve-on-merge.
type Deps struct {
	DB       DB
	Clock    clock.Clock
	Resolver Resolver
	Logger   *slog.Logger
}

// Service is the agent workflow (claims, notes, fixes, exports). Triggers are Triggers + Dispatcher.
type Service struct {
	db    DB
	clock clock.Clock
	res   Resolver
	log   *slog.Logger
}

// New returns a Service.
func New(d Deps) *Service {
	s := &Service{db: d.DB, clock: d.Clock, res: d.Resolver, log: d.Logger}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	return s
}

func validActor(a activity.Actor) error {
	if err := a.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if a.Type == activity.ActorSystem {
		return fmt.Errorf("%w: only people and agents do this", ErrForbidden)
	}
	return nil
}

// issueRef is the part of an issue the writes need.
type issueRef struct {
	id, project int64
	status      string
}

func loadIssue(ctx context.Context, q bun.IDB, id int64) (issueRef, error) {
	r := issueRef{id: id}
	err := q.QueryRowContext(ctx, `SELECT project_id, status FROM issues WHERE id = ?`, id).Scan(&r.project, &r.status)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%w: issue %d", ErrNotFound, id)
	}
	return r, err
}

func record(ctx context.Context, tx bun.Tx, now time.Time, a activity.Actor, action string, is issueRef, details map[string]any) error {
	return activity.Record(ctx, tx, now, a, activity.Entry{Action: action, TargetType: "issue", TargetID: is.id,
		ProjectID: is.project, Details: details})
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }

func nullMS(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMS(v.Int64)
	return &t
}

// RecordListExport records issue.export_list (D18: exports are actions) for an issue list export by actor,
// with details such as the query and format.
func (s *Service) RecordListExport(ctx context.Context, actor activity.Actor, details map[string]any) error {
	if err := validActor(actor); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return activity.Record(ctx, tx, s.clock.Now(), actor, activity.Entry{Action: "issue.export_list", TargetType: "issues",
			Details: details})
	})
}
