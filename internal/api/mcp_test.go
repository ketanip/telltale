package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/api"
	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
)

// All data here is made up (rule 10).

// agentEnv is a second API on the app's services with approvals wired (as wire.go does after task 5.6), on
// its own server; ingest and project creation still go through the app's server (e).
type agentEnv struct {
	*env
	api *env // same app, the API with Proposals
	clk *clock.Fake
}

func newAgentEnv(t *testing.T) *agentEnv {
	t.Helper()
	e := newEnv(t)
	cfg, err := config.Parse([]byte("url: " + testURL + "\ndata_dir: " + t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Now())
	props := proposals.New(e.a.DB, proposals.Options{Clock: clk, Budget: e.a.Tokens})
	a2, err := api.New(api.Deps{Config: cfg, Version: "test", Identity: e.a.Identity, Tokens: e.a.Tokens, Workflow: e.a.Workflow,
		Search: e.a.Search, Issues: e.a.Issues, Eraser: e.a.Eraser, Activity: e.a.Activity, Projects: e.a.Projects,
		DSN: func(string, int64) (string, error) { return "", nil },
		Budget: func(ctx context.Context, p tokens.Principal) error {
			_, err := e.a.Tokens.CheckBudget(ctx, e.a.DB.Read(), p)
			return err
		},
		BudgetUsed: func(ctx context.Context, p tokens.Principal) (int, error) {
			return e.a.Tokens.BudgetUsed(ctx, e.a.DB.Read(), p.TokenID, p.DailyActionBudget)
		},
		Proposals: props, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a2.Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &agentEnv{env: e, api: &env{t: t, a: e.a, srv: srv, ctx: e.ctx}, clk: clk}
}

type rpcOut struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

var rpcID int

// rpc sends one JSON-RPC request to /mcp with the token and returns the decoded response.
func (ae *agentEnv) rpc(token, method string, params any) rpcOut {
	ae.t.Helper()
	rpcID++
	msg := map[string]any{"jsonrpc": "2.0", "id": rpcID, "method": method}
	if params != nil {
		msg["params"] = params
	}
	r := ae.api.want(ae.api.do("POST", "/mcp", msg, req{bearer: token, header: map[string]string{
		"Accept": "application/json, text/event-stream", "MCP-Protocol-Version": "2025-06-18"}}), 200)
	var out rpcOut
	r.json(ae.t, &out)
	return out
}

type toolResult struct {
	IsError bool `json:"isError"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Structured map[string]any `json:"structuredContent"`
}

func (ae *agentEnv) call(token, tool string, args map[string]any) toolResult {
	ae.t.Helper()
	out := ae.rpc(token, "tools/call", map[string]any{"name": tool, "arguments": args})
	if out.Error != nil {
		ae.t.Fatalf("tools/call %s: %+v", tool, out.Error)
	}
	var tr toolResult
	if err := json.Unmarshal(out.Result, &tr); err != nil {
		ae.t.Fatal(err)
	}
	return tr
}

func (ae *agentEnv) toolNames(token string) []string {
	ae.t.Helper()
	var tl struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(ae.rpc(token, "tools/list", nil).Result, &tl); err != nil {
		ae.t.Fatal(err)
	}
	var names []string
	for _, t := range tl.Tools {
		names = append(names, t.Name)
		if t.InputSchema["type"] != "object" {
			ae.t.Fatalf("%s schema = %v", t.Name, t.InputSchema)
		}
	}
	return names
}

func (ae *agentEnv) issueStatus(cookie string, id int64) string {
	ae.t.Helper()
	var iss struct{ Status string }
	ae.want(ae.do("GET", fmt.Sprintf("/api/v1/issues/%d", id), nil, req{cookie: cookie}), 200).json(ae.t, &iss)
	return iss.Status
}

var agentScopes = []string{"issues:write", "comments:write", "events:read", "projects:read"}

func TestMCPInitializeToolsAndCall(t *testing.T) {
	ae := newAgentEnv(t)
	c := ae.admin()
	id := ae.issue(c, "mcp-shop")
	full := ae.token(c, map[string]any{"kind": "agent", "name": "made-up-fixer", "scopes": agentScopes, "trust_level": "full"})

	// Transport rules.
	if r := ae.api.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}, req{}); r.code != 401 ||
		!strings.Contains(r.h.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("no token = %d %v", r.code, r.h)
	}
	ae.api.want(ae.api.do("GET", "/mcp", nil, req{bearer: full}), 405)
	ae.api.want(ae.api.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"},
		req{bearer: full}), 202)
	ae.api.want(ae.api.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"},
		req{bearer: full, header: map[string]string{"Origin": "http://evil.example"}}), 403)

	var init struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Capabilities    map[string]any `json:"capabilities"`
		ServerInfo      struct{ Name string }
		Instructions    string
	}
	out := ae.rpc(full, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "made-up-client", "version": "1"}})
	if err := json.Unmarshal(out.Result, &init); err != nil || init.ProtocolVersion != "2025-06-18" ||
		init.ServerInfo.Name != "telltale" || init.Capabilities["tools"] == nil || !strings.Contains(init.Instructions, "made-up-fixer") {
		t.Fatalf("initialize = %s %v", out.Result, err)
	}
	if out := ae.rpc(full, "made/up", nil); out.Error == nil || out.Error.Code != -32601 {
		t.Fatalf("unknown method = %+v", out)
	}

	names := ae.toolNames(full)
	for _, want := range []string{"list_issues", "get_issue", "get_latest_event", "list_issue_facets", "resolve_issue",
		"ignore_issue", "snooze_issue", "assign_issue", "add_comment", "watch_issue", "list_projects", "get_agent_context",
		"list_proposals", "get_proposal"} {
		if !slices.Contains(names, want) {
			t.Errorf("missing tool %s in %v", want, names)
		}
	}
	for _, never := range []string{"discard_issue", "delete_issue", "delete_comment", "create_token", "sign_in", "merge_issues",
		"create_project", "list_activity"} { // list_activity: the token lacks activity:read
		if slices.Contains(names, never) {
			t.Errorf("unexpected tool %s", never)
		}
	}

	list := ae.call(full, "list_issues", map[string]any{"query": "is:unresolved", "project": "mcp-shop"})
	if list.IsError || list.Structured == nil || len(list.Structured["issues"].([]any)) != 1 {
		t.Fatalf("list_issues = %+v", list)
	}
	if r := ae.call(full, "get_issue", map[string]any{"issue": fmt.Sprint(id)}); r.IsError || r.Structured["status"] != "unresolved" {
		t.Fatalf("get_issue = %+v", r)
	}
	res := ae.call(full, "resolve_issue", map[string]any{"issue": fmt.Sprint(id), "resolution": "now"})
	if res.IsError || res.Structured["changed"] != true {
		t.Fatalf("resolve_issue = %+v", res)
	}
	if ae.issueStatus(c, id) != "resolved" {
		t.Fatal("not resolved")
	}
	var saw bool
	for _, en := range ae.timeline(c, id) {
		if en.Action == "issue.resolve" {
			saw = en.ActorType == "agent" && en.ActorName == "made-up-fixer" && en.Via == "mcp" && en.TrustLevel == "full"
		}
	}
	if !saw {
		t.Fatalf("no agent mcp entry: %+v", ae.timeline(c, id))
	}
	// Discard is not a tool, and unknown tools are protocol errors.
	if out := ae.rpc(full, "tools/call", map[string]any{"name": "discard_issue", "arguments": map[string]any{"issue": "1"}}); out.Error == nil {
		t.Fatalf("discard_issue = %s", out.Result)
	}
	// Invalid input is a tool error with the API's detail.
	if r := ae.call(full, "resolve_issue", map[string]any{"issue": fmt.Sprint(id), "resolution": "made-up"}); !r.IsError ||
		!strings.Contains(r.Content[0].Text, "422") && !strings.Contains(r.Content[0].Text, "400") {
		t.Fatalf("bad input = %+v", r)
	}

	// Prompts and resources.
	var pl struct{ Prompts []struct{ Name string } }
	_ = json.Unmarshal(ae.rpc(full, "prompts/list", nil).Result, &pl)
	if len(pl.Prompts) != 3 {
		t.Fatalf("prompts = %+v", pl)
	}
	if out := ae.rpc(full, "prompts/get", map[string]any{"name": "investigate_issue"}); out.Error == nil {
		t.Fatal("investigate_issue without issue accepted")
	}
	pg := ae.rpc(full, "prompts/get", map[string]any{"name": "investigate_issue", "arguments": map[string]string{"issue": "MCP-SHOP-1"}})
	if pg.Error != nil || !strings.Contains(string(pg.Result), "MCP-SHOP-1") {
		t.Fatalf("prompts/get = %+v %s", pg.Error, pg.Result)
	}
	rr := ae.rpc(full, "resources/read", map[string]any{"uri": "telltale://agent/context"})
	if rr.Error != nil || !strings.Contains(string(rr.Result), "made-up-fixer") {
		t.Fatalf("resources/read = %s", rr.Result)
	}
}

func TestMCPReadOnlyAgentCannotWrite(t *testing.T) {
	ae := newAgentEnv(t)
	c := ae.admin()
	id := ae.issue(c, "mcp-ro")
	ro := ae.token(c, map[string]any{"kind": "agent", "name": "made-up-reader", "scopes": agentScopes, "trust_level": "read_only"})
	names := ae.toolNames(ro)
	if !slices.Contains(names, "get_issue") || slices.Contains(names, "resolve_issue") || slices.Contains(names, "add_comment") {
		t.Fatalf("read-only tools = %v", names)
	}
	// Calling a hidden write tool anyway is refused by the API's own guard.
	r := ae.call(ro, "resolve_issue", map[string]any{"issue": fmt.Sprint(id)})
	if !r.IsError || !strings.Contains(r.Content[0].Text, "read_only") {
		t.Fatalf("read-only resolve = %+v", r)
	}
	if ae.issueStatus(c, id) != "unresolved" {
		t.Fatal("read-only agent changed the issue")
	}
}

type proposalView struct {
	ID          int64  `json:"id"`
	Status      string `json:"status"`
	OperationID string `json:"operation_id"`
	TargetID    int64  `json:"target_id"`
	Agent       struct {
		TokenID int64  `json:"token_id"`
		Name    string `json:"name"`
		Via     string `json:"via"`
	} `json:"agent"`
	Result map[string]any `json:"result"`
}

func TestApprovalAgentProposalApproveRejectExpire(t *testing.T) {
	ae := newAgentEnv(t)
	c := ae.admin()
	id := ae.issue(c, "mcp-approve")
	ap := ae.token(c, map[string]any{"kind": "agent", "name": "made-up-proposer", "scopes": agentScopes})

	// The write via MCP becomes a proposal; nothing changes.
	r := ae.call(ap, "resolve_issue", map[string]any{"issue": "MCP-APPROVE-1", "resolution": "now"})
	if r.IsError || r.Structured["status"] != "approval_required" {
		t.Fatalf("proposal = %+v", r)
	}
	pid := int64(r.Structured["proposal_id"].(float64))
	if ae.issueStatus(c, id) != "unresolved" {
		t.Fatal("changed before approval")
	}
	// Comments go straight through.
	if r := ae.call(ap, "add_comment", map[string]any{"issue": fmt.Sprint(id), "body": "made-up finding"}); r.IsError {
		t.Fatalf("comment = %+v", r)
	}

	// The agent sees its own proposal (MCP tool and API); people see all.
	if g := ae.call(ap, "get_proposal", map[string]any{"proposal_id": pid}); g.IsError || g.Structured["status"] != "pending" {
		t.Fatalf("get_proposal = %+v", g)
	}
	var lst struct{ Proposals []proposalView }
	ae.api.want(ae.api.do("GET", "/api/v1/proposals?status=pending", nil, req{cookie: c}), 200).json(t, &lst)
	if len(lst.Proposals) != 1 || lst.Proposals[0].ID != pid || lst.Proposals[0].OperationID != "resolve-issue" ||
		lst.Proposals[0].TargetID != id || lst.Proposals[0].Agent.Via != "mcp" || lst.Proposals[0].Agent.Name != "made-up-proposer" {
		t.Fatalf("pending = %+v", lst)
	}
	other := ae.token(c, map[string]any{"kind": "agent", "name": "made-up-stranger", "scopes": agentScopes})
	ae.api.want(ae.api.do("GET", fmt.Sprintf("/api/v1/proposals/%d", pid), nil, req{bearer: other}), 404)
	// Agents cannot approve (session only).
	ae.api.want(ae.api.do("POST", fmt.Sprintf("/api/v1/proposals/%d/approve", pid), map[string]any{}, req{bearer: ap}), 403)

	// Approve: the change runs as the agent, with the approver recorded.
	var ok struct {
		Proposal proposalView
		Applied  bool
		Response map[string]any
	}
	ae.api.want(ae.api.do("POST", fmt.Sprintf("/api/v1/proposals/%d/approve", pid), map[string]any{"note": "go ahead"},
		req{cookie: c, origin: true}), 200).json(t, &ok)
	if !ok.Applied || ok.Proposal.Status != "approved" || ok.Response["changed"] != true {
		t.Fatalf("approve = %+v", ok)
	}
	if ae.issueStatus(c, id) != "resolved" {
		t.Fatal("not resolved after approval")
	}
	var change, approve, create *entry
	tl := ae.timeline(c, id)
	for i := range tl {
		switch tl[i].Action {
		case "issue.resolve":
			change = &tl[i]
		case "proposal.approve":
			approve = &tl[i]
		case "proposal.create":
			create = &tl[i]
		}
	}
	if change == nil || change.ActorType != "agent" || change.ActorName != "made-up-proposer" || change.Via != "mcp" ||
		change.TrustLevel != "approval" {
		t.Fatalf("change entry = %+v (timeline %+v)", change, tl)
	}
	if by, _ := change.Details["approved_by"].(map[string]any); by["name"] != "admin" || by["type"] != "user" ||
		change.Details["proposal_id"] != float64(pid) {
		t.Fatalf("change details = %v", change.Details)
	}
	if approve == nil || approve.ActorType != "user" || approve.Details["outcome"] != "applied" ||
		create == nil || create.ActorType != "agent" || create.Via != "mcp" {
		t.Fatalf("approve = %+v create = %+v", approve, create)
	}
	if r := ae.api.do("POST", fmt.Sprintf("/api/v1/proposals/%d/approve", pid), nil, req{cookie: c, origin: true}); r.code != 409 ||
		r.problemCode(t) != "already_decided" {
		t.Fatalf("second approve = %d %s", r.code, r.body)
	}

	// Reject: nothing changes, the person's decision is recorded.
	r = ae.call(ap, "unresolve_issue", map[string]any{"issue": fmt.Sprint(id)})
	pid2 := int64(r.Structured["proposal_id"].(float64))
	var rej proposalView
	ae.api.want(ae.api.do("POST", fmt.Sprintf("/api/v1/proposals/%d/reject", pid2), map[string]any{"note": "keep it resolved"},
		req{cookie: c, origin: true}), 200).json(t, &rej)
	if rej.Status != "rejected" || ae.issueStatus(c, id) != "resolved" {
		t.Fatalf("reject = %+v", rej)
	}
	var sawReject bool
	for _, en := range ae.timeline(c, id) {
		sawReject = sawReject || (en.Action == "proposal.reject" && en.ActorType == "user")
	}
	if !sawReject {
		t.Fatal("no proposal.reject entry")
	}

	// Expiry: after 7 days approving is refused.
	r = ae.call(ap, "unresolve_issue", map[string]any{"issue": fmt.Sprint(id)})
	pid3 := int64(r.Structured["proposal_id"].(float64))
	ae.clk.Advance(proposals.TTL + time.Minute)
	if r := ae.api.do("POST", fmt.Sprintf("/api/v1/proposals/%d/approve", pid3), nil, req{cookie: c, origin: true}); r.code != 409 ||
		r.problemCode(t) != "expired" {
		t.Fatalf("approve expired = %d %s", r.code, r.body)
	}
	var exp proposalView
	ae.api.want(ae.api.do("GET", fmt.Sprintf("/api/v1/proposals/%d", pid3), nil, req{cookie: c}), 200).json(t, &exp)
	if exp.Status != "expired" || ae.issueStatus(c, id) != "resolved" {
		t.Fatalf("expired = %+v", exp)
	}
}

func TestApprovalFailsWhenNoLongerAllowed(t *testing.T) {
	ae := newAgentEnv(t)
	c := ae.admin()
	id := ae.issue(c, "mcp-revoked")
	ap := ae.token(c, map[string]any{"kind": "agent", "name": "made-up-proposer", "scopes": agentScopes})
	r := ae.api.want(ae.api.do("POST", fmt.Sprintf("/api/v1/issues/%d/ignore", id), nil, req{bearer: ap}), 202)
	var ar struct {
		ProposalID int64 `json:"proposal_id"`
	}
	r.json(t, &ar)
	var p proposalView
	ae.api.want(ae.api.do("GET", fmt.Sprintf("/api/v1/proposals/%d", ar.ProposalID), nil, req{cookie: c}), 200).json(t, &p)
	if p.Agent.Via != "api" {
		t.Fatalf("via = %s", p.Agent.Via)
	}
	// The agent's token is revoked before anyone approves.
	ae.want(ae.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", p.Agent.TokenID), nil, req{cookie: c, origin: true}), 204)
	var out struct {
		Proposal proposalView
		Applied  bool
	}
	ae.api.want(ae.api.do("POST", fmt.Sprintf("/api/v1/proposals/%d/approve", ar.ProposalID), nil, req{cookie: c, origin: true}),
		200).json(t, &out)
	if out.Applied || out.Proposal.Status != "failed" || out.Proposal.Result["code"] != "invalid_token" {
		t.Fatalf("approve revoked = %+v", out)
	}
	if ae.issueStatus(c, id) != "unresolved" {
		t.Fatal("changed by a revoked agent")
	}
}

func TestAgentContextAndLLMsTxt(t *testing.T) {
	ae := newAgentEnv(t)
	c := ae.admin()
	ae.issue(c, "ctx-shop")
	ap := ae.token(c, map[string]any{"kind": "agent", "name": "made-up-proposer", "scopes": agentScopes})
	var ac api.AgentContext
	ae.api.want(ae.api.do("GET", "/api/v1/agent/context", nil, req{bearer: ap}), 200).json(t, &ac)
	if ac.Kind != "agent_token" || ac.TrustLevel != "approval" || ac.Changes != "approval" || ac.Budget == nil ||
		ac.Budget.Daily != 200 || ac.Budget.Left == nil || *ac.Budget.Left != 200 || len(ac.Projects) != 1 ||
		ac.Projects[0].Slug != "ctx-shop" || ac.PendingProposals == nil || !strings.HasSuffix(ac.Links.MCP, "/mcp") ||
		!strings.Contains(ac.Markdown, "made-up-proposer") {
		t.Fatalf("agent context = %+v", ac)
	}
	ae.api.want(ae.api.do("GET", "/api/v1/agent/context", nil, req{cookie: c}), 200)

	r := ae.api.want(ae.api.do("GET", "/llms.txt", nil, req{}), 200)
	txt := string(r.body)
	if !strings.HasPrefix(r.h.Get("Content-Type"), "text/plain") || !strings.Contains(txt, "# Telltale") ||
		!strings.Contains(txt, "resolve-issue") || !strings.Contains(txt, "MCP tool resolve_issue") ||
		!strings.Contains(txt, testURL+"/mcp") || !strings.Contains(txt, "discard-issue; scope issues:write; agents: never") {
		t.Fatalf("llms.txt = %s", txt)
	}
}
