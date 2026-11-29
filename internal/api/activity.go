package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/ops/activityview"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// ActivityEntry is one row of the activity log. actor_type agent is always an agent (D18), whatever its trust.
type ActivityEntry struct {
	ID         int64           `json:"id"`
	CreatedAt  time.Time       `json:"created_at"`
	ActorType  string          `json:"actor_type" enum:"user,agent,system"`
	ActorID    *int64          `json:"actor_id,omitempty"`
	ActorName  string          `json:"actor_name"`
	Via        string          `json:"via,omitempty" enum:"ui,api,cli,mcp"`
	TrustLevel string          `json:"trust_level,omitempty" enum:"read_only,approval,full"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   *int64          `json:"target_id,omitempty"`
	ProjectID  *int64          `json:"project_id,omitempty"`
	Details    json.RawMessage `json:"details"`
}

type activityOut struct {
	Body struct {
		Entries    []ActivityEntry `json:"entries"`
		NextCursor string          `json:"next_cursor,omitempty"`
	}
}

func activityPage(p activityview.Page) *activityOut {
	out := &activityOut{}
	out.Body.Entries = make([]ActivityEntry, 0, len(p.Entries))
	for _, e := range p.Entries {
		d := e.Details
		if len(d) == 0 {
			d = json.RawMessage(`{}`)
		}
		out.Body.Entries = append(out.Body.Entries, ActivityEntry{ID: e.ID, CreatedAt: e.CreatedAt.UTC(), ActorType: e.ActorType,
			ActorID: e.ActorID, ActorName: e.ActorName, Via: e.Via, TrustLevel: e.TrustLevel, Action: e.Action,
			TargetType: e.TargetType, TargetID: e.TargetID, ProjectID: e.ProjectID, Details: d})
	}
	out.Body.NextCursor = p.Next
	return out
}

// activityFilterIn is the filter part of the activity queries. huma does not read query parameters from
// embedded structs, so each input repeats the fields and converts with filter().
type activityFilterIn struct {
	ActorType  string    `query:"actor_type" enum:"user,agent,system" doc:"people, agents or system"`
	ActorID    int64     `query:"actor_id" doc:"users.id or tokens.id (needs actor_type user or agent)"`
	Action     string    `query:"action" doc:"Exact (issue.resolve) or a prefix ending in a dot (issue.)"`
	Project    string    `query:"project" doc:"Project id or slug"`
	TargetType string    `query:"target_type"`
	TargetID   int64     `query:"target_id" doc:"Needs target_type"`
	From       time.Time `query:"from" doc:"Start (inclusive). With to, required unless a target is named; default the last 7 days."`
	To         time.Time `query:"to" doc:"End (exclusive); default now."`
}

type listActivityIn struct {
	ActorType  string    `query:"actor_type" enum:"user,agent,system" doc:"people, agents or system"`
	ActorID    int64     `query:"actor_id" doc:"users.id or tokens.id (needs actor_type user or agent)"`
	Action     string    `query:"action" doc:"Exact (issue.resolve) or a prefix ending in a dot (issue.)"`
	Project    string    `query:"project" doc:"Project id or slug"`
	TargetType string    `query:"target_type"`
	TargetID   int64     `query:"target_id" doc:"Needs target_type"`
	From       time.Time `query:"from" doc:"Start (inclusive). With to, required unless a target is named; default the last 7 days."`
	To         time.Time `query:"to" doc:"End (exclusive); default now."`
	Cursor     string    `query:"cursor"`
	Limit      int       `query:"limit" minimum:"0" maximum:"500" doc:"Default 50."`
}

func (in *listActivityIn) filter() activityFilterIn {
	return activityFilterIn{in.ActorType, in.ActorID, in.Action, in.Project, in.TargetType, in.TargetID, in.From, in.To}
}

type exportActivityIn struct {
	ActorType  string    `query:"actor_type" enum:"user,agent,system" doc:"people, agents or system"`
	ActorID    int64     `query:"actor_id" doc:"users.id or tokens.id (needs actor_type user or agent)"`
	Action     string    `query:"action" doc:"Exact (issue.resolve) or a prefix ending in a dot (issue.)"`
	Project    string    `query:"project" doc:"Project id or slug"`
	TargetType string    `query:"target_type"`
	TargetID   int64     `query:"target_id" doc:"Needs target_type"`
	From       time.Time `query:"from" doc:"Start (inclusive). With to, required unless a target is named; default the last 7 days."`
	To         time.Time `query:"to" doc:"End (exclusive); default now."`
	Format     string    `query:"format" enum:"csv,json" doc:"Default csv."`
}

func (in *exportActivityIn) filter() activityFilterIn {
	return activityFilterIn{in.ActorType, in.ActorID, in.Action, in.Project, in.TargetType, in.TargetID, in.From, in.To}
}

func (a *API) registerActivity() {
	reg(a, op{id: "list-activity", method: http.MethodGet, path: "/activity", tag: tagActivity, acc: adminRead(tokens.ScopeActivityRead),
		summary: "The org-wide activity log, newest first",
		desc:    "Admins (or tokens with activity:read). Filter by actor type, actor, action, project, target and time range.",
		errs:    []int{http.StatusBadRequest}}, a.listActivity)
	reg(a, op{id: "export-activity", method: http.MethodGet, path: "/activity/export", tag: tagActivity,
		acc:     access{scope: tokens.ScopeActivityRead, admin: true, action: "activity.export"},
		summary: "Export the activity log as CSV or JSON (the export itself is recorded)",
		errs:    []int{http.StatusBadRequest}}, a.exportActivity)
}

func (a *API) activityFilter(ctx context.Context, in activityFilterIn) (activityview.Filter, error) {
	f := activityview.Filter{ActorType: activity.ActorType(in.ActorType), ActorID: in.ActorID, Action: in.Action,
		TargetType: in.TargetType, TargetID: in.TargetID, From: in.From, To: in.To}
	if in.Project != "" {
		p, err := a.project(ctx, in.Project)
		if err != nil {
			return f, err
		}
		f.ProjectID = p.ID
	}
	if f.TargetID == 0 || f.TargetType == "" {
		now := a.clk.Now()
		if f.To.IsZero() {
			f.To = now.Add(time.Millisecond)
		}
		if f.From.IsZero() {
			f.From = f.To.Add(-7 * 24 * time.Hour)
		}
	}
	return f, nil
}

func (a *API) listActivity(ctx context.Context, in *listActivityIn) (*activityOut, error) {
	f, err := a.activityFilter(ctx, in.filter())
	if err != nil {
		return nil, err
	}
	page, err := a.d.Activity.List(ctx, f, in.Limit, in.Cursor)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return activityPage(page), nil
}

func (a *API) exportActivity(ctx context.Context, in *exportActivityIn) (*huma.StreamResponse, error) {
	f, err := a.activityFilter(ctx, in.filter())
	if err != nil {
		return nil, err
	}
	format := activityview.FormatCSV
	if in.Format == string(activityview.FormatJSON) {
		format = activityview.FormatJSON
	}
	if _, err := a.d.Activity.List(ctx, f, 1, ""); err != nil { // validate the filter before the 200 starts
		return nil, a.fail(ctx, err)
	}
	actor := callerFrom(ctx).actor()
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", format.ContentType())
		hctx.SetHeader("Content-Disposition", `attachment; filename="telltale-activity.`+string(format)+`"`)
		if _, err := a.d.Activity.Export(hctx.Context(), actor, f, format, hctx.BodyWriter()); err != nil {
			a.log.ErrorContext(hctx.Context(), "api: activity export failed", "err", err)
		}
	}}, nil
}
