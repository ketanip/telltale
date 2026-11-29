package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// IssueSummary is one row of the issue list.
type IssueSummary struct {
	ID             int64     `json:"id"`
	ShortID        string    `json:"short_id" doc:"Display id, e.g. WEB-SHOP-142"`
	ProjectID      int64     `json:"project_id"`
	ProjectSlug    string    `json:"project_slug"`
	Title          string    `json:"title"`
	Culprit        string    `json:"culprit"`
	Level          string    `json:"level" enum:"fatal,error,warning,info,debug"`
	Status         string    `json:"status" enum:"unresolved,resolved,ignored"`
	Regressed      bool      `json:"regressed"`
	Snoozed        bool      `json:"snoozed"`
	FirstSeen      time.Time `json:"first_seen"`
	LastSeen       time.Time `json:"last_seen"`
	TimesSeen      int64     `json:"times_seen"`
	UserCount      int64     `json:"user_count"`
	AssigneeUserID int64     `json:"assignee_user_id,omitempty" doc:"0/absent = unassigned"`
}

func issueSummary(i search.Issue) IssueSummary {
	return IssueSummary{ID: i.ID, ShortID: i.ShortName(), ProjectID: i.ProjectID, ProjectSlug: i.ProjectSlug, Title: i.Title,
		Culprit: i.Culprit, Level: i.Level, Status: i.Status, Regressed: i.Regressed, Snoozed: i.Snoozed,
		FirstSeen: time.UnixMilli(i.FirstSeen).UTC(), LastSeen: time.UnixMilli(i.LastSeen).UTC(), TimesSeen: i.TimesSeen,
		UserCount: i.UserCount, AssigneeUserID: i.AssigneeUserID}
}

// Snooze is an "ignore until" condition set on an issue.
type Snooze struct {
	Until          *time.Time `json:"until,omitempty"`
	UntilTimesSeen int64      `json:"until_times_seen,omitempty" doc:"Comes back when times_seen reaches this."`
	UntilUserCount int64      `json:"until_user_count,omitempty" doc:"Comes back when user_count reaches this."`
}

// Issue is one issue with everything the issue page shows.
type Issue struct {
	ID                int64           `json:"id"`
	ShortID           string          `json:"short_id"`
	ProjectID         int64           `json:"project_id"`
	ProjectSlug       string          `json:"project_slug"`
	Type              string          `json:"type" enum:"error,default"`
	Title             string          `json:"title"`
	Culprit           string          `json:"culprit"`
	Level             string          `json:"level"`
	Platform          string          `json:"platform"`
	Metadata          json.RawMessage `json:"metadata" doc:"Exception type/value and top frame (JSON object)."`
	Status            string          `json:"status" enum:"unresolved,resolved,ignored"`
	Resolution        string          `json:"resolution,omitempty" enum:"now,in_release,in_next_release"`
	ResolvedInRelease string          `json:"resolved_in_release,omitempty"`
	ResolvedAt        *time.Time      `json:"resolved_at,omitempty"`
	RegressedAt       *time.Time      `json:"regressed_at,omitempty"`
	Snooze            *Snooze         `json:"snooze,omitempty"`
	FirstSeen         time.Time       `json:"first_seen"`
	LastSeen          time.Time       `json:"last_seen"`
	TimesSeen         int64           `json:"times_seen"`
	UserCount         int64           `json:"user_count"`
	FirstRelease      string          `json:"first_release,omitempty"`
	AssigneeUserID    int64           `json:"assignee_user_id,omitempty"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

func issueOut(i errortracker.IssueDetail) Issue {
	out := Issue{ID: i.ID, ShortID: i.ShortName(), ProjectID: i.ProjectID, ProjectSlug: i.ProjectSlug, Type: i.Type,
		Title: i.Title, Culprit: i.Culprit, Level: i.Level, Platform: i.Platform, Metadata: i.Metadata, Status: i.Status,
		Resolution: i.Resolution, ResolvedInRelease: i.ResolvedInRelease, ResolvedAt: tptr(i.ResolvedAt),
		RegressedAt: tptr(i.RegressedAt), FirstSeen: i.FirstSeen, LastSeen: i.LastSeen, TimesSeen: i.TimesSeen,
		UserCount: i.UserCount, FirstRelease: i.FirstRelease, AssigneeUserID: i.AssigneeUserID, UpdatedAt: i.UpdatedAt}
	if len(out.Metadata) == 0 {
		out.Metadata = json.RawMessage(`{}`)
	}
	if i.IgnoreUntil != nil || i.IgnoreUntilTimesSeen > 0 || i.IgnoreUntilUserCount > 0 {
		out.Snooze = &Snooze{Until: tptr(i.IgnoreUntil), UntilTimesSeen: i.IgnoreUntilTimesSeen, UntilUserCount: i.IgnoreUntilUserCount}
	}
	return out
}

// Facet is the value distribution of one tag key.
type Facet struct {
	Key    string       `json:"key"`
	Total  int64        `json:"total"`
	Values []FacetValue `json:"values"`
}

// FacetValue is one tag value with its share in percent.
type FacetValue struct {
	Value   string  `json:"value"`
	Count   int64   `json:"count"`
	Percent float64 `json:"percent"`
}

func facetsOut(fs []search.Facet) []Facet {
	out := make([]Facet, 0, len(fs))
	for _, f := range fs {
		vals := make([]FacetValue, 0, len(f.Values))
		for _, v := range f.Values {
			vals = append(vals, FacetValue(v))
		}
		out = append(out, Facet{Key: f.Key, Total: f.Total, Values: vals})
	}
	return out
}

// ---- inputs ---------------------------------------------------------------------------------------------

type searchIn struct {
	Query   string `query:"query" maxLength:"2000" doc:"Search query, e.g. is:unresolved level:error release:1.4.2 \"timeout\". Empty = all issues."`
	Project string `query:"project" doc:"Limit to one project (id or slug)."`
	Sort    string `query:"sort" enum:"last_seen,first_seen,times_seen,users,date,new,freq,user" doc:"Sort order (descending). Default last_seen."`
	Cursor  string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit   int    `query:"limit" minimum:"0" maximum:"100" doc:"Page size, default 25."`
}

type countsIn struct {
	Query   string `query:"query" maxLength:"2000"`
	Project string `query:"project" doc:"Limit to one project (id or slug)."`
}

type queryFacetsIn struct {
	Query     string   `query:"query" maxLength:"2000"`
	Project   string   `query:"project" doc:"Limit to one project (id or slug)."`
	Keys      []string `query:"keys" doc:"Tag keys; empty = every key."`
	Top       int      `query:"top" minimum:"0" maximum:"100" doc:"Values per key, default 10."`
	MaxIssues int      `query:"max_issues" minimum:"0" maximum:"10000" doc:"Issues aggregated, default 1000."`
}

type issueRefIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
}

type issueFacetsIn struct {
	Issue string   `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Keys  []string `query:"keys" doc:"Tag keys; empty = every key."`
	Top   int      `query:"top" minimum:"0" maximum:"100"`
}

type resolveBody struct {
	Resolution string `json:"resolution,omitempty" enum:"now,in_release,in_next_release" doc:"Default now."`
	Release    string `json:"release,omitempty" maxLength:"200" doc:"Version for in_release."`
}

func (b resolveBody) resolution() workflow.Resolution {
	kind := b.Resolution
	if kind == "" {
		kind = workflow.ResolveNow
	}
	return workflow.Resolution{Kind: kind, Release: b.Release}
}

type resolveIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  resolveBody
}

type snoozeIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		Until  *time.Time `json:"until,omitempty" doc:"Come back at this time."`
		Events int64      `json:"events,omitempty" minimum:"0" doc:"Come back after this many more events."`
		Users  int64      `json:"users,omitempty" minimum:"0" doc:"Come back after this many more affected users."`
	}
}

type mergeIn struct {
	Issue string `path:"issue" doc:"Target issue (id or short id): the sources are merged into it."`
	Body  struct {
		Sources []string `json:"sources" minItems:"1" maxItems:"100" doc:"Issues to merge into the target (ids or short ids)."`
	}
}

type assignIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		UserID int64 `json:"user_id" minimum:"1"`
	}
}

type bulkIn struct {
	Body struct {
		IDs []int64 `json:"ids" minItems:"1" maxItems:"1000"`
	}
}

type bulkResolveIn struct {
	Body struct {
		IDs        []int64 `json:"ids" minItems:"1" maxItems:"1000"`
		Resolution string  `json:"resolution,omitempty" enum:"now,in_release,in_next_release" doc:"Default now."`
		Release    string  `json:"release,omitempty" maxLength:"200" doc:"Version for in_release."`
	}
}

type bulkAssignIn struct {
	Body struct {
		IDs    []int64 `json:"ids" minItems:"1" maxItems:"1000"`
		UserID int64   `json:"user_id" minimum:"0" doc:"0 unassigns."`
	}
}

// ---- outputs --------------------------------------------------------------------------------------------

type issueListOut struct {
	Body struct {
		Issues     []IssueSummary `json:"issues"`
		NextCursor string         `json:"next_cursor,omitempty"`
		Query      string         `json:"query" doc:"The query as understood (canonical form)."`
	}
}

// StatusCounts are the issue counts per status tab for a query.
type StatusCounts struct {
	Unresolved int64 `json:"unresolved"`
	Resolved   int64 `json:"resolved"`
	Ignored    int64 `json:"ignored"`
	Regressed  int64 `json:"regressed" doc:"Part of unresolved."`
	Snoozed    int64 `json:"snoozed" doc:"Part of ignored."`
}

type countsOut struct{ Body StatusCounts }

type facetsOutBody struct {
	Body struct {
		Facets []Facet `json:"facets"`
	}
}

type issueOutBody struct {
	Status   int
	Location string `header:"Location"`
	Body     Issue
}

// IssueChange is the result of a workflow action: whether it changed anything, and the issue after it.
type IssueChange struct {
	Changed bool  `json:"changed" doc:"false = already in that state (no activity entry written)."`
	Issue   Issue `json:"issue"`
}

type issueChangeOut struct{ Body IssueChange }

// BulkResult says which issues a bulk call changed.
type BulkResult struct {
	Changed []int64 `json:"changed"`
	Skipped []int64 `json:"skipped" doc:"Already in the requested state."`
}

type bulkOut struct{ Body BulkResult }

type mergeOut struct {
	Body struct {
		Merged []int64 `json:"merged"`
		Issue  Issue   `json:"issue"`
	}
}

type changedOut struct {
	Body struct {
		Changed bool `json:"changed"`
	}
}

// ---- operations -----------------------------------------------------------------------------------------

func (a *API) registerIssues() {
	t := tagIssues
	ir, iw := tokens.ScopeIssuesRead, tokens.ScopeIssuesWrite
	reg(a, op{id: "list-issues", method: http.MethodGet, path: "/issues", tag: t, acc: read(ir),
		summary: "Search issues",
		desc: "Query language: free text matches title and culprit; filters is:unresolved|resolved|ignored|regressed|snoozed|assigned|unassigned, " +
			"assigned:me|none|<user id>, level:, project:<slug>, release:, environment:, first-seen:/last-seen: (-24h, >2026-11-01), " +
			"times-seen:>10, users:>5, any tag key:value; ! negates; [a,b] is OR. Keyset paging with next_cursor.",
		errs: []int{http.StatusBadRequest}}, a.listIssues)
	reg(a, op{id: "count-issues", method: http.MethodGet, path: "/issues/counts", tag: t, acc: read(ir),
		summary: "Issue counts per status tab for a query (status terms ignored)", errs: []int{http.StatusBadRequest}}, a.countIssues)
	reg(a, op{id: "list-issue-search-facets", method: http.MethodGet, path: "/issues/facets", tag: t, acc: read(ir),
		summary: "Top tag values over the issues matching a query", errs: []int{http.StatusBadRequest}}, a.queryFacets)
	reg(a, op{id: "get-issue", method: http.MethodGet, path: "/issues/{issue}", tag: t, acc: read(ir),
		summary: "Get an issue by id or short id",
		desc:    "A short id of an issue that was merged answers 308 with Location of the issue it was merged into (and that issue as the body).",
		errs:    []int{http.StatusNotFound}}, a.getIssue)
	reg(a, op{id: "list-issue-facets", method: http.MethodGet, path: "/issues/{issue}/facets", tag: t, acc: read(ir),
		summary: "Top tag values of one issue", errs: []int{http.StatusNotFound}}, a.issueFacets)
	reg(a, op{id: "resolve-issue", method: http.MethodPost, path: "/issues/{issue}/resolve", tag: t, acc: write(iw, "issue.resolve"),
		summary: "Resolve an issue (now, in a release, or in the next release)", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.resolve)
	reg(a, op{id: "unresolve-issue", method: http.MethodPost, path: "/issues/{issue}/unresolve", tag: t, acc: write(iw, "issue.unresolve"),
		summary: "Put a resolved or ignored issue back to unresolved", errs: []int{http.StatusNotFound}}, a.unresolve)
	reg(a, op{id: "ignore-issue", method: http.MethodPost, path: "/issues/{issue}/ignore", tag: t, acc: write(iw, "issue.ignore"),
		summary: "Ignore an issue forever", errs: []int{http.StatusNotFound}}, a.ignore)
	reg(a, op{id: "snooze-issue", method: http.MethodPost, path: "/issues/{issue}/snooze", tag: t, acc: write(iw, "issue.snooze"),
		summary: "Ignore an issue until a time, a number of events or of users", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.snooze)
	reg(a, op{id: "discard-issue", method: http.MethodPost, path: "/issues/{issue}/discard", tag: t, acc: write(iw, "issue.discard"),
		summary: "Drop future events of an issue before they are stored",
		desc:    "Never allowed for agent tokens (D16).", errs: []int{http.StatusNotFound}}, a.discard)
	reg(a, op{id: "stop-discarding-issue", method: http.MethodDelete, path: "/issues/{issue}/discard", tag: t,
		acc: write(iw, "issue.stop_discard"), summary: "Store future events of a discarded issue again",
		errs: []int{http.StatusNotFound}}, a.stopDiscard)
	reg(a, op{id: "merge-issues", method: http.MethodPost, path: "/issues/{issue}/merge", tag: t, acc: write(iw, "issue.merge"),
		summary: "Merge issues into this one (same project)", errs: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict}}, a.merge)
	reg(a, op{id: "assign-issue", method: http.MethodPut, path: "/issues/{issue}/assignee", tag: t, acc: write(iw, "issue.assign"),
		summary: "Assign an issue to a person", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.assign)
	reg(a, op{id: "unassign-issue", method: http.MethodDelete, path: "/issues/{issue}/assignee", tag: t, acc: write(iw, "issue.unassign"),
		summary: "Clear an issue's assignee", errs: []int{http.StatusNotFound}}, a.unassign)
	reg(a, op{id: "delete-issue", method: http.MethodDelete, path: "/issues/{issue}", tag: t, acc: write(iw, "issue.delete"),
		status: http.StatusNoContent, summary: "Delete an issue and its events",
		desc: "Never allowed for agent tokens (D16).", errs: []int{http.StatusNotFound}}, a.deleteIssue)
	reg(a, op{id: "bulk-resolve-issues", method: http.MethodPost, path: "/issues/bulk/resolve", tag: t, acc: write(iw, "issue.resolve"),
		summary: "Resolve many issues (all or nothing)", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.bulkResolve)
	reg(a, op{id: "bulk-unresolve-issues", method: http.MethodPost, path: "/issues/bulk/unresolve", tag: t, acc: write(iw, "issue.unresolve"),
		summary: "Unresolve many issues", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.bulkUnresolve)
	reg(a, op{id: "bulk-ignore-issues", method: http.MethodPost, path: "/issues/bulk/ignore", tag: t, acc: write(iw, "issue.ignore"),
		summary: "Ignore many issues", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.bulkIgnore)
	reg(a, op{id: "bulk-assign-issues", method: http.MethodPost, path: "/issues/bulk/assign", tag: t, acc: write(iw, "issue.assign"),
		summary: "Assign (or with user_id 0 unassign) many issues", errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.bulkAssign)
}

// issue resolves a path reference: a numeric id, or a short id (PROJECT-SLUG-123, case-insensitive),
// following merge redirects.
func (a *API) issue(ctx context.Context, ref string) (errortracker.IssueDetail, bool, error) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		iss, err := a.d.Issues.Issue(ctx, id)
		if err != nil {
			return iss, false, a.fail(ctx, err)
		}
		return iss, false, nil
	}
	i := strings.LastIndexByte(ref, '-')
	n, err := strconv.ParseInt(ref[i+1:], 10, 64)
	if i <= 0 || err != nil || n <= 0 {
		return errortracker.IssueDetail{}, false, problem(http.StatusNotFound, "not_found", "no issue "+ref)
	}
	iss, redirected, err := a.d.Issues.IssueByShortID(ctx, strings.ToLower(ref[:i]), n)
	if err != nil {
		return iss, false, a.fail(ctx, err)
	}
	return iss, redirected, nil
}

func (a *API) issueID(ctx context.Context, ref string) (int64, error) {
	iss, _, err := a.issue(ctx, ref)
	return iss.ID, err
}

func (a *API) scope(ctx context.Context, project string) ([]int64, error) {
	if project == "" {
		return nil, nil
	}
	p, err := a.project(ctx, project)
	if err != nil {
		return nil, err
	}
	return []int64{p.ID}, nil
}

func (a *API) parse(ctx context.Context, query, project string) (search.Query, error) {
	q, err := search.Parse(query)
	if err != nil {
		return q, a.fail(ctx, err)
	}
	if q.ProjectIDs, err = a.scope(ctx, project); err != nil {
		return q, err
	}
	q.Viewer = callerFrom(ctx).userID()
	return q, nil
}

func (a *API) listIssues(ctx context.Context, in *searchIn) (*issueListOut, error) {
	q, err := a.parse(ctx, in.Query, in.Project)
	if err != nil {
		return nil, err
	}
	if q.Sort, err = search.ParseSort(in.Sort); err != nil {
		return nil, a.fail(ctx, err)
	}
	res, err := a.d.Search.Run(ctx, q, search.Page{Limit: in.Limit, Cursor: in.Cursor})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &issueListOut{}
	out.Body.Issues = make([]IssueSummary, 0, len(res.Issues))
	for _, i := range res.Issues {
		out.Body.Issues = append(out.Body.Issues, issueSummary(i))
	}
	out.Body.NextCursor, out.Body.Query = res.NextCursor, q.String()
	return out, nil
}

func (a *API) countIssues(ctx context.Context, in *countsIn) (*countsOut, error) {
	q, err := a.parse(ctx, in.Query, in.Project)
	if err != nil {
		return nil, err
	}
	c, err := a.d.Search.StatusCounts(ctx, q)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &countsOut{Body: StatusCounts(c)}, nil
}

func (a *API) queryFacets(ctx context.Context, in *queryFacetsIn) (*facetsOutBody, error) {
	q, err := a.parse(ctx, in.Query, in.Project)
	if err != nil {
		return nil, err
	}
	fs, err := a.d.Search.QueryFacets(ctx, q, search.FacetOptions{Keys: in.Keys, Top: in.Top, MaxIssues: in.MaxIssues})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &facetsOutBody{}
	out.Body.Facets = facetsOut(fs)
	return out, nil
}

func (a *API) getIssue(ctx context.Context, in *issueRefIn) (*issueOutBody, error) {
	iss, redirected, err := a.issue(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	out := &issueOutBody{Status: http.StatusOK, Body: issueOut(iss)}
	if redirected {
		out.Status = http.StatusPermanentRedirect
		out.Location = a.d.Config.BaseURL() + BasePath + "/issues/" + strconv.FormatInt(iss.ID, 10)
	}
	return out, nil
}

func (a *API) issueFacets(ctx context.Context, in *issueFacetsIn) (*facetsOutBody, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	fs, err := a.d.Search.IssueFacets(ctx, id, search.FacetOptions{Keys: in.Keys, Top: in.Top})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &facetsOutBody{}
	out.Body.Facets = facetsOut(fs)
	return out, nil
}

// change runs one single-issue workflow call and returns the issue after it.
func (a *API) change(ctx context.Context, ref string, fn func(id int64) (bool, error)) (*issueChangeOut, error) {
	id, err := a.issueID(ctx, ref)
	if err != nil {
		return nil, err
	}
	changed, err := fn(id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	iss, err := a.d.Issues.Issue(ctx, id)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &issueChangeOut{Body: IssueChange{Changed: changed, Issue: issueOut(iss)}}, nil
}

func (a *API) resolve(ctx context.Context, in *resolveIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.Resolve(ctx, callerFrom(ctx).actor(), id, in.Body.resolution())
	})
}

func (a *API) unresolve(ctx context.Context, in *issueRefIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.Unresolve(ctx, callerFrom(ctx).actor(), id)
	})
}

func (a *API) ignore(ctx context.Context, in *issueRefIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.Ignore(ctx, callerFrom(ctx).actor(), id)
	})
}

func (a *API) snooze(ctx context.Context, in *snoozeIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		sp := workflow.SnoozeSpec{Events: in.Body.Events, Users: in.Body.Users}
		if in.Body.Until != nil {
			sp.Until = *in.Body.Until
		}
		return true, a.d.Workflow.Snooze(ctx, callerFrom(ctx).actor(), id, sp)
	})
}

func (a *API) discard(ctx context.Context, in *issueRefIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.DiscardFuture(ctx, callerFrom(ctx).actor(), id)
	})
}

func (a *API) stopDiscard(ctx context.Context, in *issueRefIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.StopDiscarding(ctx, callerFrom(ctx).actor(), id)
	})
}

func (a *API) assign(ctx context.Context, in *assignIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.Assign(ctx, callerFrom(ctx).actor(), id, in.Body.UserID)
	})
}

func (a *API) unassign(ctx context.Context, in *issueRefIn) (*issueChangeOut, error) {
	return a.change(ctx, in.Issue, func(id int64) (bool, error) {
		return a.d.Workflow.Unassign(ctx, callerFrom(ctx).actor(), id)
	})
}

func (a *API) merge(ctx context.Context, in *mergeIn) (*mergeOut, error) {
	target, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	src := make([]int64, 0, len(in.Body.Sources))
	for _, s := range in.Body.Sources {
		id, err := a.issueID(ctx, s)
		if err != nil {
			return nil, err
		}
		src = append(src, id)
	}
	res, err := a.d.Workflow.Merge(ctx, callerFrom(ctx).actor(), target, src)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	iss, err := a.d.Issues.Issue(ctx, target)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &mergeOut{}
	out.Body.Merged, out.Body.Issue = nonNil(res.Merged), issueOut(iss)
	return out, nil
}

func (a *API) deleteIssue(ctx context.Context, in *issueRefIn) (*noContent, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	if err := a.d.Workflow.DeleteIssue(ctx, callerFrom(ctx).actor(), id); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func nonNil(s []int64) []int64 {
	if s == nil {
		return []int64{}
	}
	return s
}

func (a *API) bulk(ctx context.Context, res workflow.BulkResult, err error) (*bulkOut, error) {
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &bulkOut{Body: BulkResult{Changed: nonNil(res.Changed), Skipped: nonNil(res.Skipped)}}, nil
}

func (a *API) bulkResolve(ctx context.Context, in *bulkResolveIn) (*bulkOut, error) {
	res, err := a.d.Workflow.BulkResolve(ctx, callerFrom(ctx).actor(), in.Body.IDs,
		resolveBody{Resolution: in.Body.Resolution, Release: in.Body.Release}.resolution())
	return a.bulk(ctx, res, err)
}

func (a *API) bulkUnresolve(ctx context.Context, in *bulkIn) (*bulkOut, error) {
	res, err := a.d.Workflow.BulkUnresolve(ctx, callerFrom(ctx).actor(), in.Body.IDs)
	return a.bulk(ctx, res, err)
}

func (a *API) bulkIgnore(ctx context.Context, in *bulkIn) (*bulkOut, error) {
	res, err := a.d.Workflow.BulkIgnore(ctx, callerFrom(ctx).actor(), in.Body.IDs)
	return a.bulk(ctx, res, err)
}

func (a *API) bulkAssign(ctx context.Context, in *bulkAssignIn) (*bulkOut, error) {
	res, err := a.d.Workflow.BulkAssign(ctx, callerFrom(ctx).actor(), in.Body.IDs, in.Body.UserID)
	return a.bulk(ctx, res, err)
}
