package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/agentwork"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/ops/activityview"
)

// The agent workflow (Phase 11): claims with a lease, structured notes and ratings, linked fixes and the CI
// "merged" hook, agent triggers, the per-agent activity and budgets view, and the issue exports (copy for
// agent Markdown, JSON, issue lists as CSV/JSON).

const tagAgentWork = "agent-workflow"

// MaxIssueExport is the most issues one list export writes.
const MaxIssueExport = 10000

// ---- types ----------------------------------------------------------------------------------------------

// IssueClaim is the live lease on an issue. holder_type agent is always an agent (D18).
type IssueClaim struct {
	IssueID    int64     `json:"issue_id"`
	HolderType string    `json:"holder_type" enum:"user,agent"`
	HolderID   int64     `json:"holder_id" doc:"users.id, or tokens.id for an agent"`
	HolderName string    `json:"holder_name"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func claimOut(c agentwork.Claim) IssueClaim {
	return IssueClaim{IssueID: c.IssueID, HolderType: string(c.HolderType), HolderID: c.HolderID, HolderName: c.HolderName,
		ExpiresAt: c.ExpiresAt.UTC()}
}

type claimStateOut struct {
	Body struct {
		Claimed bool        `json:"claimed"`
		Claim   *IssueClaim `json:"claim,omitempty"`
	}
}

type claimOutBody struct {
	Body struct {
		Claim   IssueClaim `json:"claim"`
		Renewed bool       `json:"renewed" doc:"true when the caller already held the issue and the lease was extended"`
	}
}

type claimIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		LeaseMinutes int `json:"lease_minutes,omitempty" minimum:"0" maximum:"1440" doc:"1 to 1440; default 30."`
	}
}

// NoteLink is a link of a note.
type NoteLink struct {
	URL   string `json:"url" maxLength:"2048" format:"uri"`
	Title string `json:"title,omitempty" maxLength:"200"`
}

// IssueNote is a structured note. author_type agent is always an agent (D18).
type IssueNote struct {
	ID         int64      `json:"id"`
	IssueID    int64      `json:"issue_id"`
	Kind       string     `json:"kind" enum:"analysis,root_cause,fix_plan,progress,handoff"`
	AuthorType string     `json:"author_type" enum:"user,agent"`
	AuthorID   int64      `json:"author_id"`
	AuthorName string     `json:"author_name"`
	Body       string     `json:"body" doc:"Markdown"`
	Confidence *float64   `json:"confidence,omitempty" doc:"0 to 1"`
	Links      []NoteLink `json:"links"`
	Helpful    int        `json:"helpful" doc:"People who rated it helpful"`
	Unhelpful  int        `json:"unhelpful"`
	MyRating   int        `json:"my_rating" doc:"Your rating: 1, -1 or 0"`
	CreatedAt  time.Time  `json:"created_at"`
}

func noteOut(n agentwork.Note) IssueNote {
	links := make([]NoteLink, 0, len(n.Links))
	for _, l := range n.Links {
		links = append(links, NoteLink(l))
	}
	return IssueNote{ID: n.ID, IssueID: n.IssueID, Kind: n.Kind, AuthorType: string(n.AuthorType), AuthorID: n.AuthorID,
		AuthorName: n.AuthorName, Body: n.Body, Confidence: n.Confidence, Links: links, Helpful: n.Helpful, Unhelpful: n.Unhelpful,
		MyRating: n.MyRating, CreatedAt: n.CreatedAt.UTC()}
}

type notesOut struct {
	Body struct {
		Notes []IssueNote `json:"notes"`
	}
}

type noteOutBody struct{ Body IssueNote }

type addNoteIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		Kind       string     `json:"kind" enum:"analysis,root_cause,fix_plan,progress,handoff"`
		Body       string     `json:"body" minLength:"1" maxLength:"20000" doc:"Markdown"`
		Confidence *float64   `json:"confidence,omitempty" minimum:"0" maximum:"1"`
		Links      []NoteLink `json:"links,omitempty" maxItems:"20"`
	}
}

type rateNoteIn struct {
	NoteID int64 `path:"note_id"`
	Body   struct {
		Rating int `json:"rating" minimum:"-1" maximum:"1" doc:"1 helpful, -1 not helpful, 0 clears your rating"`
	}
}

// IssueFix is a PR, MR or commit linked to an issue.
type IssueFix struct {
	ID             int64      `json:"id"`
	IssueID        int64      `json:"issue_id"`
	URL            string     `json:"url"`
	Provider       string     `json:"provider" enum:"github,gitlab,other"`
	Kind           string     `json:"kind" enum:"pull_request,commit,other"`
	Title          string     `json:"title,omitempty"`
	Status         string     `json:"status" enum:"open,merged,closed"`
	ResolveOnMerge string     `json:"resolve_on_merge" enum:"none,now,next_release"`
	LinkedByType   string     `json:"linked_by_type" enum:"user,agent"`
	LinkedByID     int64      `json:"linked_by_id"`
	LinkedByName   string     `json:"linked_by_name"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at,omitempty"`
}

func fixOut(f agentwork.Fix) IssueFix {
	return IssueFix{ID: f.ID, IssueID: f.IssueID, URL: f.URL, Provider: f.Provider, Kind: f.Kind, Title: f.Title, Status: f.Status,
		ResolveOnMerge: f.ResolveOnMerge, LinkedByType: string(f.LinkedByType), LinkedByID: f.LinkedByID, LinkedByName: f.LinkedByName,
		CreatedAt: f.CreatedAt.UTC(), UpdatedAt: f.UpdatedAt.UTC(), MergedAt: tptr(f.MergedAt)}
}

type fixesOut struct {
	Body struct {
		Fixes []IssueFix `json:"fixes"`
	}
}

type fixOutBody struct{ Body IssueFix }

type fixChangeOut struct {
	Body struct {
		Changed bool     `json:"changed"`
		Fix     IssueFix `json:"fix"`
	}
}

type linkFixIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		URL            string `json:"url" minLength:"8" maxLength:"2048" doc:"Pull/merge request or commit URL; the provider is detected from it."`
		Title          string `json:"title,omitempty" maxLength:"300"`
		Status         string `json:"status,omitempty" enum:"open,merged,closed" doc:"Default open."`
		ResolveOnMerge string `json:"resolve_on_merge,omitempty" enum:"none,now,next_release" doc:"What fix/merged does to the issue. Default none."`
	}
}

type fixIDIn struct {
	FixID int64 `path:"fix_id"`
}

type updateFixIn struct {
	FixID int64 `path:"fix_id"`
	Body  struct {
		Title          *string `json:"title,omitempty" maxLength:"300"`
		Status         *string `json:"status,omitempty" enum:"open,merged,closed" doc:"merged runs the merge path (may resolve the issue)."`
		ResolveOnMerge *string `json:"resolve_on_merge,omitempty" enum:"none,now,next_release"`
	}
}

type fixMergedIn struct {
	Issue string `path:"issue" doc:"Issue id, or short id such as WEB-SHOP-142"`
	Body  struct {
		FixID      int64  `json:"fix_id,omitempty" doc:"The fix; or give url; or neither when the issue has exactly one open fix."`
		URL        string `json:"url,omitempty" maxLength:"2048" doc:"Linked first when not linked yet."`
		Title      string `json:"title,omitempty" maxLength:"300"`
		Resolution string `json:"resolution,omitempty" enum:"none,now,next_release" doc:"Overrides the fix's resolve_on_merge."`
	}
}

type fixMergedOut struct {
	Body struct {
		Fix      IssueFix `json:"fix"`
		Changed  bool     `json:"changed" doc:"The fix became merged now (false: it already was)."`
		Resolved bool     `json:"resolved" doc:"The issue was resolved by this call."`
		Resolve  string   `json:"resolve" enum:"none,now,next_release"`
	}
}

// AgentTrigger is a per-project rule that sends a signed webhook to an agent endpoint. The signing secret is
// write-only (rule 10).
type AgentTrigger struct {
	ID          int64     `json:"id"`
	ProjectID   int64     `json:"project_id"`
	Name        string    `json:"name"`
	OnCreated   bool      `json:"on_created"`
	OnRegressed bool      `json:"on_regressed"`
	Query       string    `json:"query" doc:"Issue search the issue must match; empty = every issue."`
	URL         string    `json:"url"`
	MaxPerHour  int       `json:"max_per_hour"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func triggerOut(t agentwork.Trigger) AgentTrigger {
	return AgentTrigger{ID: t.ID, ProjectID: t.ProjectID, Name: t.Name, OnCreated: t.OnCreated, OnRegressed: t.OnRegressed,
		Query: t.Query, URL: t.URL, MaxPerHour: t.MaxPerHour, Enabled: t.Enabled, CreatedAt: t.CreatedAt.UTC(), UpdatedAt: t.UpdatedAt.UTC()}
}

type triggersOut struct {
	Body struct {
		Triggers []AgentTrigger `json:"triggers"`
	}
}

type triggerOutBody struct{ Body AgentTrigger }

type triggerFields struct {
	Name        *string `json:"name,omitempty" minLength:"1" maxLength:"100"`
	OnCreated   *bool   `json:"on_created,omitempty" doc:"Default true on create."`
	OnRegressed *bool   `json:"on_regressed,omitempty" doc:"Default true on create."`
	Query       *string `json:"query,omitempty" maxLength:"2000"`
	URL         *string `json:"url,omitempty" maxLength:"2048" doc:"The agent endpoint (http or https)."`
	Secret      *string `json:"secret,omitempty" minLength:"16" maxLength:"256" writeOnly:"true" doc:"HMAC signing secret; required on create, never returned."`
	MaxPerHour  *int    `json:"max_per_hour,omitempty" minimum:"1" maximum:"3600" doc:"Default 30."`
	Enabled     *bool   `json:"enabled,omitempty"`
}

func (f triggerFields) input() agentwork.TriggerInput {
	return agentwork.TriggerInput{Name: f.Name, OnCreated: f.OnCreated, OnRegressed: f.OnRegressed, Query: f.Query, URL: f.URL,
		Secret: f.Secret, MaxPerHour: f.MaxPerHour, Enabled: f.Enabled}
}

type createTriggerIn struct {
	Body struct {
		Project     string `json:"project" doc:"Project id or slug"`
		Name        string `json:"name" minLength:"1" maxLength:"100"`
		OnCreated   *bool  `json:"on_created,omitempty" doc:"Default true."`
		OnRegressed *bool  `json:"on_regressed,omitempty" doc:"Default true."`
		Query       string `json:"query,omitempty" maxLength:"2000" doc:"Issue search the issue must match; empty = every issue."`
		URL         string `json:"url" maxLength:"2048" doc:"The agent endpoint (http or https)."`
		Secret      string `json:"secret" minLength:"16" maxLength:"256" writeOnly:"true" doc:"HMAC signing secret, never returned."`
		MaxPerHour  *int   `json:"max_per_hour,omitempty" minimum:"1" maximum:"3600" doc:"Default 30."`
		Enabled     *bool  `json:"enabled,omitempty" doc:"Default true."`
	}
}

type triggerIDIn struct {
	TriggerID int64 `path:"trigger_id"`
}

type updateTriggerIn struct {
	TriggerID int64 `path:"trigger_id"`
	Body      triggerFields
}

type listTriggersIn struct {
	Project string `query:"project" doc:"Project id or slug; empty = all projects."`
}

// TriggerDelivery is one row of a trigger's delivery log.
type TriggerDelivery struct {
	ID           int64      `json:"id"`
	TriggerID    int64      `json:"trigger_id"`
	IssueID      int64      `json:"issue_id,omitempty"`
	Event        string     `json:"event" enum:"issue_created,issue_regressed,test"`
	Status       string     `json:"status" enum:"pending,delivered,failed,skipped"`
	Attempts     int        `json:"attempts"`
	NextAttempt  *time.Time `json:"next_attempt_at,omitempty"`
	ResponseCode int        `json:"response_code,omitempty"`
	LastError    string     `json:"last_error,omitempty" doc:"rate_limited for a delivery skipped by max_per_hour."`
	CreatedAt    time.Time  `json:"created_at"`
	DeliveredAt  *time.Time `json:"delivered_at,omitempty"`
}

func triggerDeliveryOut(d agentwork.Delivery) TriggerDelivery {
	return TriggerDelivery{ID: d.ID, TriggerID: d.TriggerID, IssueID: d.IssueID, Event: d.Event, Status: d.Status, Attempts: d.Attempts,
		NextAttempt: tptr(d.NextAttempt), ResponseCode: d.ResponseCode, LastError: d.LastError, CreatedAt: d.CreatedAt.UTC(),
		DeliveredAt: tptr(d.DeliveredAt)}
}

type triggerDeliveriesIn struct {
	TriggerID int64 `path:"trigger_id"`
	Before    int64 `query:"before" doc:"Delivery id: return older ones (paging)."`
	Limit     int   `query:"limit" minimum:"0" maximum:"100" doc:"Default 50."`
}

type triggerDeliveriesOut struct {
	Body struct {
		Deliveries []TriggerDelivery `json:"deliveries"`
	}
}

type triggerDeliveryOutBody struct{ Body TriggerDelivery }

// AgentBudgetRow is one agent token in the budgets view.
type AgentBudgetRow struct {
	TokenID            int64      `json:"token_id"`
	Name               string     `json:"name"`
	Prefix             string     `json:"prefix"`
	TrustLevel         string     `json:"trust_level" enum:"read_only,approval,full"`
	RateLimitPerMinute int        `json:"rate_limit_per_minute"`
	DailyBudget        int        `json:"daily_budget"`
	UsedToday          int        `json:"used_today"`
	LeftToday          int        `json:"left_today"`
	BudgetResetsAt     time.Time  `json:"budget_resets_at"`
	PendingProposals   *int       `json:"pending_proposals,omitempty" doc:"Absent when approvals are not available."`
	LastUsedAt         *time.Time `json:"last_used_at,omitempty" doc:"Last authenticated request."`
	LastActionAt       *time.Time `json:"last_action_at,omitempty" doc:"Last state change."`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
}

type agentBudgetsOut struct {
	Body struct {
		Agents []AgentBudgetRow `json:"agents"`
	}
}

type agentSummaryIn struct {
	TokenID int64     `path:"token_id"`
	From    time.Time `query:"from" doc:"Start (inclusive); default 30 days ago."`
	To      time.Time `query:"to" doc:"End (exclusive); default now. At most 92 days after from."`
}

// AgentActivitySummary is what one agent did over a range.
type AgentActivitySummary struct {
	Agent    AgentBudgetRow             `json:"agent"`
	From     time.Time                  `json:"from"`
	To       time.Time                  `json:"to"`
	Total    int                        `json:"total"`
	ByAction []activityview.ActionCount `json:"by_action"`
	ByDay    []activityview.DayCount    `json:"by_day" doc:"Days in the organisation's budget time zone."`
}

type agentSummaryOut struct{ Body AgentActivitySummary }

type issueExportOut struct{ Body agentwork.IssueExport }

type exportIssuesIn struct {
	Query   string `query:"query" maxLength:"2000" doc:"Search query (same language as list-issues)."`
	Project string `query:"project" doc:"Limit to one project (id or slug)."`
	Sort    string `query:"sort" enum:"last_seen,first_seen,times_seen,users,date,new,freq,user"`
	Format  string `query:"format" enum:"csv,json" doc:"Default csv."`
	Limit   int    `query:"limit" minimum:"0" maximum:"10000" doc:"Most issues written; default 10000."`
}

// ---- registration ---------------------------------------------------------------------------------------

func (a *API) registerAgentWork() {
	a.h.OpenAPI().Tags = append(a.h.OpenAPI().Tags, &huma.Tag{Name: tagAgentWork,
		Description: "Agent workflow: claims, structured notes, linked fixes, agent triggers, agent activity and exports."})
	t := tagAgentWork
	ir, iw, nw := tokens.ScopeIssuesRead, tokens.ScopeIssuesWrite, tokens.ScopeNotesWrite
	nf := http.StatusNotFound
	bad := http.StatusBadRequest

	// 11.1 claims
	reg(a, op{id: "get-issue-claim", method: http.MethodGet, path: "/issues/{issue}/claim", tag: t, acc: read(ir), mcp: true,
		summary: "Who holds an issue (claim with a lease)", errs: []int{nf}}, a.getClaim)
	reg(a, op{id: "claim-issue", method: http.MethodPost, path: "/issues/{issue}/claim", tag: t, acc: write(iw, "issue.claim"), mcp: true,
		summary: "Claim an issue for a while (default 30 minutes, at most 24 hours)",
		desc: "Tells others you are working on it. Claiming an issue you hold renews the lease. Someone else's live claim " +
			"answers 409 code claimed with the holder.", errs: []int{bad, nf, http.StatusConflict}}, a.claim)
	reg(a, op{id: "renew-issue-claim", method: http.MethodPost, path: "/issues/{issue}/claim/renew", tag: t,
		acc: write(iw, "issue.claim_renew"), mcp: true, summary: "Extend your claim on an issue",
		errs: []int{bad, nf}}, a.renewClaim)
	reg(a, op{id: "release-issue-claim", method: http.MethodDelete, path: "/issues/{issue}/claim", tag: t,
		acc: write(iw, "issue.claim_release"), mcp: true, summary: "Release a claim",
		desc: "The holder releases; a person may also release someone else's claim.", errs: []int{nf, http.StatusConflict}}, a.releaseClaim)

	// 11.2 notes
	reg(a, op{id: "list-issue-notes", method: http.MethodGet, path: "/issues/{issue}/notes", tag: t, acc: read(ir), mcp: true,
		summary: "Structured notes on an issue, oldest first, with ratings", errs: []int{nf}}, a.listNotes)
	reg(a, op{id: "add-issue-note", method: http.MethodPost, path: "/issues/{issue}/notes", tag: t, acc: write(nw, "issue.note"),
		mcp: true, status: http.StatusCreated, summary: "Add a structured note (analysis, root cause, fix plan, progress, handoff)",
		desc: "Approval-mode agents may add notes without approval.", errs: []int{bad, nf}}, a.addNote)
	reg(a, op{id: "rate-issue-note", method: http.MethodPut, path: "/notes/{note_id}/rating", tag: t, acc: write(nw, "issue.note_rate"),
		summary: "Rate a note helpful or not (people only)", errs: []int{bad, nf}}, a.rateNote)

	// 11.3 fixes
	reg(a, op{id: "list-issue-fixes", method: http.MethodGet, path: "/issues/{issue}/fixes", tag: t, acc: read(ir), mcp: true,
		summary: "Fixes (PRs, commits) linked to an issue", errs: []int{nf}}, a.listFixes)
	reg(a, op{id: "link-issue-fix", method: http.MethodPost, path: "/issues/{issue}/fixes", tag: t, acc: write(iw, "issue.fix_link"),
		mcp: true, status: http.StatusCreated, summary: "Link a fix (pull request or commit URL) to an issue",
		errs: []int{bad, nf, http.StatusConflict}}, a.linkFix)
	reg(a, op{id: "update-issue-fix", method: http.MethodPatch, path: "/fixes/{fix_id}", tag: t, acc: write(iw, "issue.fix_update"),
		summary: "Change a linked fix (title, status, resolve on merge)", errs: []int{bad, nf}}, a.updateFix)
	reg(a, op{id: "unlink-issue-fix", method: http.MethodDelete, path: "/fixes/{fix_id}", tag: t, acc: write(iw, "issue.fix_unlink"),
		status: http.StatusNoContent, summary: "Unlink a fix from its issue", errs: []int{nf}}, a.unlinkFix)
	reg(a, op{id: "mark-issue-fix-merged", method: http.MethodPost, path: "/issues/{issue}/fix/merged", tag: t,
		acc: write(iw, "issue.fix_merged"), summary: "CI hook: a fix was merged (may resolve the issue)",
		desc: "Call from CI with a token. Marks the fix merged and, per its resolve_on_merge (or resolution), resolves the issue " +
			"now or in the next release; a later event in a newer release reopens it as a regression.",
		errs: []int{bad, nf}}, a.fixMerged)

	// 11.4 triggers: admins only; agents may never configure them (they send issue data to any URL).
	at, aw := tokens.ScopeAlertsRead, tokens.ScopeAlertsWrite
	if a.d.AgentTriggers != nil {
		reg(a, op{id: "list-agent-triggers", method: http.MethodGet, path: "/agent-triggers", tag: t, acc: adminRead(at),
			summary: "Agent triggers (signed webhooks to an agent on new or regressed issues)", errs: []int{nf}}, a.listTriggers)
		reg(a, op{id: "create-agent-trigger", method: http.MethodPost, path: "/agent-triggers", tag: t,
			acc: adminWrite(aw, "agent_trigger.create"), status: http.StatusCreated, summary: "Create an agent trigger",
			desc: "Webhooks are signed like notification webhooks: X-Telltale-Signature = sha256=HMAC-SHA-256(secret, timestamp + \".\" + body), " +
				"X-Telltale-Timestamp, X-Telltale-Delivery, X-Telltale-Event agent.issue_created|agent.issue_regressed|agent.test. People only.",
			errs: []int{bad, nf}}, a.createTrigger)
		reg(a, op{id: "get-agent-trigger", method: http.MethodGet, path: "/agent-triggers/{trigger_id}", tag: t, acc: adminRead(at),
			summary: "Get an agent trigger", errs: []int{nf}}, a.getTrigger)
		reg(a, op{id: "update-agent-trigger", method: http.MethodPatch, path: "/agent-triggers/{trigger_id}", tag: t,
			acc: adminWrite(aw, "agent_trigger.update"), summary: "Change an agent trigger (people only)", errs: []int{bad, nf}}, a.updateTrigger)
		reg(a, op{id: "delete-agent-trigger", method: http.MethodDelete, path: "/agent-triggers/{trigger_id}", tag: t,
			acc: adminWrite(aw, "agent_trigger.delete"), status: http.StatusNoContent, summary: "Delete an agent trigger",
			errs: []int{nf}}, a.deleteTrigger)
		reg(a, op{id: "test-agent-trigger", method: http.MethodPost, path: "/agent-triggers/{trigger_id}/test", tag: t,
			acc: adminWrite(aw, "agent_trigger.test"), summary: "Send a test delivery now", errs: []int{nf}}, a.testTrigger)
		reg(a, op{id: "list-agent-trigger-deliveries", method: http.MethodGet, path: "/agent-triggers/{trigger_id}/deliveries", tag: t,
			acc: adminRead(at), summary: "Delivery log of an agent trigger, newest first", errs: []int{nf}}, a.listTriggerDeliveries)
	}

	// 11.5 agent activity and budgets
	ar := tokens.ScopeActivityRead
	reg(a, op{id: "list-agent-budgets", method: http.MethodGet, path: "/agents", tag: t, acc: adminRead(ar),
		summary: "Agent tokens with today's budget use, pending proposals and last use"}, a.agentBudgets)
	reg(a, op{id: "get-agent-activity-summary", method: http.MethodGet, path: "/agents/{token_id}/activity", tag: t, acc: adminRead(ar),
		summary: "What one agent did: actions by type and by day, budget used today",
		desc:    "The entries themselves: list-activity with actor_type=agent&actor_id=<token id>.", errs: []int{bad, nf}}, a.agentSummary)

	// 11.6 exports
	reg(a, op{id: "export-issue-for-agent", method: http.MethodGet, path: "/issues/{issue}/export/agent", tag: t, acc: read(ir), mcp: true,
		summary: "Copy for agent: the issue as compact Markdown",
		desc:    "Issue, latest event (exception, stack trace most recent call first, breadcrumbs, tags), notes, fixes, claim and the links to act on it.",
		errs:    []int{nf},
		resp: map[string]*huma.Response{"200": {Description: "Markdown.",
			Content: map[string]*huma.MediaType{"text/markdown": {Schema: &huma.Schema{Type: "string"}}}}}}, a.exportIssueMarkdown)
	reg(a, op{id: "export-issue", method: http.MethodGet, path: "/issues/{issue}/export", tag: t, acc: read(ir), mcp: true,
		summary: "The issue with its latest event, notes, fixes and claim as JSON", errs: []int{nf}}, a.exportIssueJSON)
	reg(a, op{id: "export-issues", method: http.MethodGet, path: "/issues/export", tag: t, acc: read(ir),
		summary: "Export the issues matching a search as CSV or JSON (the export is recorded)",
		errs:    []int{bad},
		resp: map[string]*huma.Response{"200": {Description: "CSV (header row first) or a JSON array.", Content: map[string]*huma.MediaType{
			"text/csv": {Schema: &huma.Schema{Type: "string"}}, "application/json": {Schema: &huma.Schema{Type: "array",
				Items: &huma.Schema{Type: "object"}}}}}}}, a.exportIssues)
}

// awFail maps agentwork errors to problems, then falls back to fail.
func (a *API) awFail(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	m := strings.ReplaceAll(err.Error(), "agentwork: ", "")
	var ce *agentwork.ClaimedError
	switch {
	case errors.As(err, &ce):
		p := problem(http.StatusConflict, "claimed", m)
		p.Errors = []*huma.ErrorDetail{{Message: "held by " + ce.Holder.HolderName, Location: "claim",
			Value: claimOut(ce.Holder)}}
		return p
	case errors.Is(err, agentwork.ErrNotFound):
		return problem(http.StatusNotFound, "not_found", m)
	case errors.Is(err, agentwork.ErrAgentForbidden):
		return problem(http.StatusForbidden, "agent_forbidden", m)
	case errors.Is(err, agentwork.ErrForbidden):
		return problem(http.StatusForbidden, "forbidden", m)
	case errors.Is(err, agentwork.ErrConflict):
		return problem(http.StatusConflict, "conflict", m)
	case errors.Is(err, agentwork.ErrInvalid):
		return problem(http.StatusBadRequest, "invalid_input", m)
	}
	return a.fail(ctx, err)
}

// ---- claims ---------------------------------------------------------------------------------------------

func (a *API) getClaim(ctx context.Context, in *issueRefIn) (*claimStateOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	c, err := a.d.AgentWork.GetClaim(ctx, id)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &claimStateOut{}
	if c != nil {
		co := claimOut(*c)
		out.Body.Claimed, out.Body.Claim = true, &co
	}
	return out, nil
}

func (a *API) claim(ctx context.Context, in *claimIn) (*claimOutBody, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	c, renewed, err := a.d.AgentWork.ClaimIssue(ctx, callerFrom(ctx).actor(), id, time.Duration(in.Body.LeaseMinutes)*time.Minute)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &claimOutBody{}
	out.Body.Claim, out.Body.Renewed = claimOut(c), renewed
	return out, nil
}

func (a *API) renewClaim(ctx context.Context, in *claimIn) (*claimOutBody, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	c, err := a.d.AgentWork.RenewClaim(ctx, callerFrom(ctx).actor(), id, time.Duration(in.Body.LeaseMinutes)*time.Minute)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &claimOutBody{}
	out.Body.Claim, out.Body.Renewed = claimOut(c), true
	return out, nil
}

func (a *API) releaseClaim(ctx context.Context, in *issueRefIn) (*changedOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	changed, err := a.d.AgentWork.ReleaseClaim(ctx, callerFrom(ctx).actor(), id)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &changedOut{}
	out.Body.Changed = changed
	return out, nil
}

// ---- notes ----------------------------------------------------------------------------------------------

func (a *API) listNotes(ctx context.Context, in *issueRefIn) (*notesOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	ns, err := a.d.AgentWork.ListNotes(ctx, id, callerFrom(ctx).userID())
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &notesOut{}
	out.Body.Notes = make([]IssueNote, 0, len(ns))
	for _, n := range ns {
		out.Body.Notes = append(out.Body.Notes, noteOut(n))
	}
	return out, nil
}

func (a *API) addNote(ctx context.Context, in *addNoteIn) (*noteOutBody, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	links := make([]agentwork.Link, 0, len(in.Body.Links))
	for _, l := range in.Body.Links {
		links = append(links, agentwork.Link(l))
	}
	n, err := a.d.AgentWork.AddNote(ctx, callerFrom(ctx).actor(), id, agentwork.NewNote{Kind: in.Body.Kind, Body: in.Body.Body,
		Confidence: in.Body.Confidence, Links: links})
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &noteOutBody{Body: noteOut(n)}, nil
}

func (a *API) rateNote(ctx context.Context, in *rateNoteIn) (*changedOut, error) {
	changed, err := a.d.AgentWork.RateNote(ctx, callerFrom(ctx).actor(), in.NoteID, in.Body.Rating)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &changedOut{}
	out.Body.Changed = changed
	return out, nil
}

// ---- fixes ----------------------------------------------------------------------------------------------

func (a *API) listFixes(ctx context.Context, in *issueRefIn) (*fixesOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	fs, err := a.d.AgentWork.ListFixes(ctx, id)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &fixesOut{}
	out.Body.Fixes = make([]IssueFix, 0, len(fs))
	for _, f := range fs {
		out.Body.Fixes = append(out.Body.Fixes, fixOut(f))
	}
	return out, nil
}

func (a *API) linkFix(ctx context.Context, in *linkFixIn) (*fixOutBody, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	f, err := a.d.AgentWork.LinkFix(ctx, callerFrom(ctx).actor(), id, agentwork.NewFix{URL: in.Body.URL, Title: in.Body.Title,
		Status: in.Body.Status, ResolveOnMerge: in.Body.ResolveOnMerge})
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &fixOutBody{Body: fixOut(f)}, nil
}

func (a *API) updateFix(ctx context.Context, in *updateFixIn) (*fixChangeOut, error) {
	f, changed, err := a.d.AgentWork.UpdateFix(ctx, callerFrom(ctx).actor(), in.FixID, agentwork.FixUpdate{Title: in.Body.Title,
		Status: in.Body.Status, ResolveOnMerge: in.Body.ResolveOnMerge})
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &fixChangeOut{}
	out.Body.Changed, out.Body.Fix = changed, fixOut(f)
	return out, nil
}

func (a *API) unlinkFix(ctx context.Context, in *fixIDIn) (*noContent, error) {
	if err := a.d.AgentWork.UnlinkFix(ctx, callerFrom(ctx).actor(), in.FixID); err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) fixMerged(ctx context.Context, in *fixMergedIn) (*fixMergedOut, error) {
	id, err := a.issueID(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	res, err := a.d.AgentWork.MarkMerged(ctx, callerFrom(ctx).actor(), id, agentwork.MergedInput{FixID: in.Body.FixID, URL: in.Body.URL,
		Title: in.Body.Title, Resolution: in.Body.Resolution})
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &fixMergedOut{}
	out.Body.Fix, out.Body.Changed, out.Body.Resolved, out.Body.Resolve = fixOut(res.Fix), res.Changed, res.Resolved, res.Resolve
	if out.Body.Resolve == "" {
		out.Body.Resolve = agentwork.ResolveNone
	}
	return out, nil
}

// ---- triggers -------------------------------------------------------------------------------------------

func (a *API) listTriggers(ctx context.Context, in *listTriggersIn) (*triggersOut, error) {
	var pid int64
	if in.Project != "" {
		p, err := a.project(ctx, in.Project)
		if err != nil {
			return nil, err
		}
		pid = p.ID
	}
	ts, err := a.d.AgentTriggers.List(ctx, pid)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &triggersOut{}
	out.Body.Triggers = make([]AgentTrigger, 0, len(ts))
	for _, t := range ts {
		out.Body.Triggers = append(out.Body.Triggers, triggerOut(t))
	}
	return out, nil
}

func (a *API) createTrigger(ctx context.Context, in *createTriggerIn) (*triggerOutBody, error) {
	p, err := a.project(ctx, in.Body.Project)
	if err != nil {
		return nil, err
	}
	b := in.Body
	t, err := a.d.AgentTriggers.Create(ctx, callerFrom(ctx).actor(), p.ID, agentwork.TriggerInput{Name: &b.Name, OnCreated: b.OnCreated,
		OnRegressed: b.OnRegressed, Query: &b.Query, URL: &b.URL, Secret: &b.Secret, MaxPerHour: b.MaxPerHour, Enabled: b.Enabled})
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &triggerOutBody{Body: triggerOut(t)}, nil
}

func (a *API) getTrigger(ctx context.Context, in *triggerIDIn) (*triggerOutBody, error) {
	t, err := a.d.AgentTriggers.Get(ctx, in.TriggerID)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &triggerOutBody{Body: triggerOut(t)}, nil
}

func (a *API) updateTrigger(ctx context.Context, in *updateTriggerIn) (*triggerOutBody, error) {
	t, err := a.d.AgentTriggers.Update(ctx, callerFrom(ctx).actor(), in.TriggerID, in.Body.input())
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &triggerOutBody{Body: triggerOut(t)}, nil
}

func (a *API) deleteTrigger(ctx context.Context, in *triggerIDIn) (*noContent, error) {
	if err := a.d.AgentTriggers.Delete(ctx, callerFrom(ctx).actor(), in.TriggerID); err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) testTrigger(ctx context.Context, in *triggerIDIn) (*triggerDeliveryOutBody, error) {
	d, err := a.d.AgentTriggers.Test(ctx, callerFrom(ctx).actor(), in.TriggerID)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &triggerDeliveryOutBody{Body: triggerDeliveryOut(d)}, nil
}

func (a *API) listTriggerDeliveries(ctx context.Context, in *triggerDeliveriesIn) (*triggerDeliveriesOut, error) {
	ds, err := a.d.AgentTriggers.ListDeliveries(ctx, in.TriggerID, in.Limit, in.Before)
	if err != nil {
		return nil, a.awFail(ctx, err)
	}
	out := &triggerDeliveriesOut{}
	out.Body.Deliveries = make([]TriggerDelivery, 0, len(ds))
	for _, d := range ds {
		out.Body.Deliveries = append(out.Body.Deliveries, triggerDeliveryOut(d))
	}
	return out, nil
}

// ---- agent activity and budgets (11.5) ------------------------------------------------------------------

// budgetRow builds one agent's row: today's use counts its activity entries in the budget day (the same
// count tokens.CheckBudget enforces), pending proposals come from the proposals service when wired.
func (a *API) budgetRow(ctx context.Context, t tokens.Token) (AgentBudgetRow, *activityview.AgentSummary, error) {
	now := a.clk.Now()
	start, end := a.d.Tokens.DayBounds(now)
	r := AgentBudgetRow{TokenID: t.ID, Name: t.Name, Prefix: t.Prefix, TrustLevel: t.TrustLevel, RateLimitPerMinute: t.RateLimitPerMinute,
		BudgetResetsAt: end.UTC(), LastUsedAt: tptr(t.LastUsedAt), ExpiresAt: tptr(t.ExpiresAt)}
	if t.DailyActionBudget != nil {
		r.DailyBudget = *t.DailyActionBudget
	}
	today, err := a.d.Activity.AgentSummary(ctx, t.ID, start, end, nil)
	if err != nil {
		return r, nil, err
	}
	r.UsedToday = today.Total
	r.LeftToday = max(0, r.DailyBudget-r.UsedToday)
	r.LastActionAt = tptr(today.LastAt)
	if a.d.Proposals != nil {
		list, _, err := a.d.Proposals.List(ctx, proposals.Filter{Status: proposals.StatusPending, TokenID: t.ID, Limit: 100})
		if err != nil {
			return r, nil, err
		}
		n := len(list)
		r.PendingProposals = &n
	}
	return r, &today, nil
}

func (a *API) agentBudgets(ctx context.Context, _ *struct{}) (*agentBudgetsOut, error) {
	ts, err := a.d.Tokens.List(ctx, tokens.KindAgent, false)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &agentBudgetsOut{}
	out.Body.Agents = make([]AgentBudgetRow, 0, len(ts))
	for _, t := range ts {
		r, _, err := a.budgetRow(ctx, t)
		if err != nil {
			return nil, a.fail(ctx, err)
		}
		out.Body.Agents = append(out.Body.Agents, r)
	}
	return out, nil
}

func (a *API) agentSummary(ctx context.Context, in *agentSummaryIn) (*agentSummaryOut, error) {
	t, err := a.d.Tokens.Get(ctx, in.TokenID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	if t.Kind != tokens.KindAgent {
		return nil, problem(http.StatusNotFound, "not_found", "no agent token with that id")
	}
	row, _, err := a.budgetRow(ctx, t)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	to, from := in.To, in.From
	if to.IsZero() {
		to = a.clk.Now().Add(time.Millisecond)
	}
	if from.IsZero() {
		from = to.Add(-30 * 24 * time.Hour)
	}
	start, _ := a.d.Tokens.DayBounds(a.clk.Now())
	s, err := a.d.Activity.AgentSummary(ctx, t.ID, from, to, start.Location())
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &agentSummaryOut{Body: AgentActivitySummary{Agent: row, From: s.From, To: s.To, Total: s.Total, ByAction: s.ByAction,
		ByDay: s.ByDay}}, nil
}

// ---- exports (11.6) -------------------------------------------------------------------------------------

func (a *API) buildExport(ctx context.Context, ref string) (agentwork.IssueExport, error) {
	iss, _, err := a.issue(ctx, ref)
	if err != nil {
		return agentwork.IssueExport{}, err
	}
	var ev *errortracker.EventDetail
	e, err := a.d.Issues.LatestEvent(ctx, iss.ID)
	switch {
	case err == nil:
		ev = &e
	case errors.Is(err, errortracker.ErrNotFound):
	default:
		return agentwork.IssueExport{}, a.fail(ctx, err)
	}
	x, err := a.d.AgentWork.BuildExport(ctx, iss, ev, a.d.Config.BaseURL())
	if err != nil {
		return x, a.awFail(ctx, err)
	}
	return x, nil
}

func (a *API) exportIssueMarkdown(ctx context.Context, in *issueRefIn) (*huma.StreamResponse, error) {
	x, err := a.buildExport(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	md := x.Markdown()
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", "text/markdown; charset=utf-8")
		_, _ = io.WriteString(hctx.BodyWriter(), md)
	}}, nil
}

func (a *API) exportIssueJSON(ctx context.Context, in *issueRefIn) (*issueExportOut, error) {
	x, err := a.buildExport(ctx, in.Issue)
	if err != nil {
		return nil, err
	}
	return &issueExportOut{Body: x}, nil
}

func (a *API) exportIssues(ctx context.Context, in *exportIssuesIn) (*huma.StreamResponse, error) {
	q, err := a.parse(ctx, in.Query, in.Project)
	if err != nil {
		return nil, err
	}
	if q.Sort, err = search.ParseSort(in.Sort); err != nil {
		return nil, a.fail(ctx, err)
	}
	limit := in.Limit
	if limit <= 0 || limit > MaxIssueExport {
		limit = MaxIssueExport
	}
	first, err := a.d.Search.Run(ctx, q, search.Page{Limit: min(limit, search.MaxLimit)}) // validates before the 200 starts
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	format := agentwork.ListCSV
	if in.Format == string(agentwork.ListJSON) {
		format = agentwork.ListJSON
	}
	actor := callerFrom(ctx).actor()
	if err := a.d.AgentWork.RecordListExport(ctx, actor, map[string]any{"query": q.String(), "format": string(format), "limit": limit}); err != nil {
		return nil, a.awFail(ctx, err)
	}
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", format.ContentType())
		hctx.SetHeader("Content-Disposition", `attachment; filename="telltale-issues.`+string(format)+`"`)
		lw := agentwork.NewListWriter(hctx.BodyWriter(), format, a.d.Config.BaseURL())
		page := first
		for {
			rest := limit - lw.Rows()
			if len(page.Issues) > rest {
				page.Issues = page.Issues[:rest]
			}
			if err := lw.Write(page.Issues); err != nil {
				a.log.ErrorContext(hctx.Context(), "api: issue export failed", "err", err)
				return
			}
			if page.NextCursor == "" || lw.Rows() >= limit {
				break
			}
			page, err = a.d.Search.Run(hctx.Context(), q, search.Page{Limit: min(limit-lw.Rows(), search.MaxLimit), Cursor: page.NextCursor})
			if err != nil {
				a.log.ErrorContext(hctx.Context(), "api: issue export failed", "err", err)
				return
			}
		}
		if err := lw.Close(); err != nil {
			a.log.ErrorContext(hctx.Context(), "api: issue export failed", "err", err)
		}
	}}, nil
}
