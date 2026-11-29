// Package activity writes the append-only activity log (D18): one row per state change, in the same
// transaction as the change, with the actor taken from authentication (never from a request body).
//
// Every module that changes state calls Record inside its db.Write transaction. Reading the log (org-wide
// view, per-issue timeline, per-agent view) lives in the identity/ops modules, not here.
package activity

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/uptrace/bun"
)

// ActorType is who caused a state change (activity_log.actor_type).
type ActorType string

// Actor types.
const (
	ActorUser   ActorType = "user"
	ActorAgent  ActorType = "agent"
	ActorSystem ActorType = "system"
)

// Via values: where a user or agent acted from.
const (
	ViaUI  = "ui"
	ViaAPI = "api"
	ViaCLI = "cli"
	ViaMCP = "mcp"
)

// Agent trust levels (D16).
const (
	TrustReadOnly = "read_only"
	TrustApproval = "approval"
	TrustFull     = "full"
)

// Actor identifies who performed a write. Validate enforces the activity_log CHECK constraints up front:
// system has no ID and no Via; user and agent have both; only agents have a TrustLevel.
type Actor struct {
	Type       ActorType
	ID         *int64 // users.id or tokens.id; nil for system
	Name       string // display-name snapshot ("ketan", "claude-fixer", "retention")
	Via        string // ui | api | cli | mcp; empty for system
	TrustLevel string // read_only | approval | full; agent only
}

// UserActor is a signed-in person acting through via.
func UserActor(id int64, name, via string) Actor {
	return Actor{Type: ActorUser, ID: &id, Name: name, Via: via}
}

// AgentActor is an agent token acting through via with its trust level at the time.
func AgentActor(id int64, name, via, trust string) Actor {
	return Actor{Type: ActorAgent, ID: &id, Name: name, Via: via, TrustLevel: trust}
}

// SystemActor is a job or automatic action named name (e.g. "ingest", "retention", "cli").
func SystemActor(name string) Actor { return Actor{Type: ActorSystem, Name: name} }

// IsAgent reports whether the actor is an agent (D18: agent actions are always marked as agent).
func (a Actor) IsAgent() bool { return a.Type == ActorAgent }

// Validate reports whether the actor satisfies the activity_log CHECK constraints.
func (a Actor) Validate() error {
	if n := len(a.Name); n < 1 || n > 100 {
		return errors.New("actor name must be 1-100 characters")
	}
	switch a.Type {
	case ActorSystem:
		if a.ID != nil || a.Via != "" || a.TrustLevel != "" {
			return errors.New("system actor has no id, via or trust level")
		}
	case ActorUser:
		if a.ID == nil || !validVia(a.Via) || a.TrustLevel != "" {
			return errors.New("user actor needs an id and via (ui, api, cli, mcp)")
		}
	case ActorAgent:
		if a.ID == nil || !validVia(a.Via) || !validTrust(a.TrustLevel) {
			return errors.New("agent actor needs an id, via and trust level")
		}
	default:
		return errors.New("unknown actor type")
	}
	return nil
}

func validVia(v string) bool   { return v == ViaUI || v == ViaAPI || v == ViaCLI || v == ViaMCP }
func validTrust(t string) bool { return t == TrustReadOnly || t == TrustApproval || t == TrustFull }

// Entry is one state change. Action is dotted lower case (issue.resolve, token.create, org.update).
// Issue-scoped actions (comments, notes, claims) use TargetType "issue". ProjectID 0 means org-wide.
type Entry struct {
	Action     string
	TargetType string
	TargetID   int64 // 0 = none
	ProjectID  int64 // 0 = org-wide
	Details    map[string]any
}

type detailsKey struct{}

// WithDetails returns ctx carrying extra details that Record merges into every entry written with it (or a
// context derived from it). Keys the writer sets itself win. The management API uses it to mark the change
// an approved agent proposal replays with details.approved_by and details.proposal_id (D16, task 5.6).
// Extras already on ctx are kept unless extra sets the same key.
func WithDetails(ctx context.Context, extra map[string]any) context.Context {
	prev, _ := ctx.Value(detailsKey{}).(map[string]any)
	merged := make(map[string]any, len(prev)+len(extra))
	for k, v := range prev {
		merged[k] = v
	}
	for k, v := range extra {
		merged[k] = v
	}
	return context.WithValue(ctx, detailsKey{}, merged)
}

// Record inserts one activity_log row inside tx (the caller's db.Write transaction), at time now.
func Record(ctx context.Context, tx bun.IDB, now time.Time, a Actor, e Entry) error {
	if err := a.Validate(); err != nil {
		return err
	}
	details := e.Details
	if details == nil {
		details = map[string]any{}
	}
	if extra, _ := ctx.Value(detailsKey{}).(map[string]any); len(extra) > 0 {
		merged := make(map[string]any, len(details)+len(extra))
		for k, v := range extra {
			merged[k] = v
		}
		for k, v := range details { // the writer's own keys win
			merged[k] = v
		}
		details = merged
	}
	dj, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO activity_log
		(created_at, actor_type, actor_id, actor_name, via, trust_level, action, target_type, target_id, project_id, details)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		now.UnixMilli(), string(a.Type), a.ID, a.Name, nullable(a.Via), nullable(a.TrustLevel),
		e.Action, e.TargetType, nullableID(e.TargetID), nullableID(e.ProjectID), string(dj))
	return err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
