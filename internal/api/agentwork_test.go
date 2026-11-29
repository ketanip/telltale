package api_test

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ketanip/telltale/internal/api"
	"github.com/ketanip/telltale/internal/modules/errortracker/agentwork"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/config"
)

// agentWorkEnv is a second API on the app's services with the agent workflow wired (wire.go wires it in the
// real app; until then this test builds it the same way).
func agentWorkEnv(t *testing.T) (*env, *env, *agentwork.Triggers) {
	t.Helper()
	e := newEnv(t)
	cfg, _ := config.Parse([]byte("url: " + testURL + "\ndata_dir: " + t.TempDir()))
	lg := slog.New(slog.DiscardHandler)
	aw := agentwork.New(agentwork.Deps{DB: e.a.DB, Resolver: e.a.Workflow, Logger: lg})
	sealer, err := notifications.NewAESSealer(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	tr, err := agentwork.NewTriggers(agentwork.TriggerDeps{DB: e.a.DB, Sealer: sealer, Matcher: agentwork.SearchMatcher{Search: e.a.Search},
		BaseURL: cfg.BaseURL(), Logger: lg})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := api.New(api.Deps{Config: cfg, Version: "test", Identity: e.a.Identity, Tokens: e.a.Tokens, Workflow: e.a.Workflow,
		Search: e.a.Search, Issues: e.a.Issues, Eraser: e.a.Eraser, Activity: e.a.Activity, Projects: e.a.Projects,
		DSN: func(string, int64) (string, error) { return "", nil }, AgentWork: aw, AgentTriggers: tr})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a2.Mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return e, &env{t: t, a: e.a, srv: srv, ctx: e.ctx}, tr
}

type awHookRecorder struct {
	mu   sync.Mutex
	n    int
	body []byte
	h    http.Header
}

func (h *awHookRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.n++
	h.body, h.h = b, r.Header.Clone()
	h.mu.Unlock()
	w.WriteHeader(200)
}

func TestAgentWorkflowAPI(t *testing.T) {
	e, w, _ := agentWorkEnv(t)
	c := e.admin()
	id := e.issue(c, "agentwork")
	fixer := e.token(c, map[string]any{"kind": "agent", "name": "made-up-fixer", "trust_level": "full",
		"scopes": []string{"issues:write", "notes:write"}})
	approver := e.token(c, map[string]any{"kind": "agent", "name": "made-up-careful", "scopes": []string{"issues:read", "notes:write"}})
	ci := e.token(c, map[string]any{"kind": "api", "name": "made-up-ci", "scopes": []string{"issues:write"}})
	issue := fmt.Sprintf("/api/v1/issues/%d", id)

	// 11.1 claim: the agent holds it, a person gets 409 with the holder, the holder renews.
	var cl struct {
		Claim   api.IssueClaim
		Renewed bool
	}
	w.want(w.do("POST", issue+"/claim", map[string]any{"lease_minutes": 15}, req{bearer: fixer}), 200).json(t, &cl)
	if cl.Claim.HolderType != "agent" || cl.Claim.HolderName != "made-up-fixer" || cl.Renewed {
		t.Fatalf("claim = %+v", cl)
	}
	r := w.want(w.do("POST", issue+"/claim", map[string]any{}, req{cookie: c, origin: true}), 409)
	if r.problemCode(t) != "claimed" || !strings.Contains(string(r.body), "made-up-fixer") {
		t.Fatalf("409 = %s", r.body)
	}
	w.want(w.do("POST", issue+"/claim/renew", map[string]any{"lease_minutes": 60}, req{bearer: fixer}), 200).json(t, &cl)
	if !cl.Renewed {
		t.Fatal("renew not reported")
	}
	var st struct {
		Claimed bool
		Claim   *api.IssueClaim
	}
	w.want(w.do("GET", issue+"/claim", nil, req{bearer: approver}), 200).json(t, &st)
	if !st.Claimed || st.Claim.HolderType != "agent" {
		t.Fatalf("claim state = %+v", st)
	}

	// 11.2 notes: an approval-mode agent writes notes directly; people rate them.
	var note api.IssueNote
	w.want(w.do("POST", issue+"/notes", map[string]any{"kind": "root_cause", "body": "The cart misses a **sku** check.",
		"confidence": 0.7, "links": []map[string]string{{"url": "https://git.example.test/shop/cart.py", "title": "cart.py"}}},
		req{bearer: approver}), 201).json(t, &note)
	if note.AuthorType != "agent" || note.AuthorName != "made-up-careful" || *note.Confidence != 0.7 {
		t.Fatalf("note = %+v", note)
	}
	w.want(w.do("PUT", fmt.Sprintf("/api/v1/notes/%d/rating", note.ID), map[string]any{"rating": 1}, req{cookie: c, origin: true}), 200)
	w.want(w.do("PUT", fmt.Sprintf("/api/v1/notes/%d/rating", note.ID), map[string]any{"rating": 1}, req{bearer: fixer}), 403)
	var notes struct{ Notes []api.IssueNote }
	w.want(w.do("GET", issue+"/notes", nil, req{cookie: c}), 200).json(t, &notes)
	if len(notes.Notes) != 1 || notes.Notes[0].Helpful != 1 || notes.Notes[0].MyRating != 1 {
		t.Fatalf("notes = %+v", notes)
	}

	// 11.3 fixes: the agent links a PR; CI (API token) reports it merged and the issue resolves.
	var fix api.IssueFix
	w.want(w.do("POST", issue+"/fixes", map[string]any{"url": "https://github.com/acme/shop/pull/12", "resolve_on_merge": "now"},
		req{bearer: fixer}), 201).json(t, &fix)
	if fix.Provider != "github" || fix.Kind != "pull_request" || fix.LinkedByType != "agent" {
		t.Fatalf("fix = %+v", fix)
	}
	var merged struct {
		Fix      api.IssueFix
		Resolved bool
		Resolve  string
	}
	w.want(w.do("POST", issue+"/fix/merged", map[string]any{"url": fix.URL}, req{bearer: ci}), 200).json(t, &merged)
	if !merged.Resolved || merged.Fix.Status != "merged" || merged.Resolve != "now" {
		t.Fatalf("merged = %+v", merged)
	}
	var iss struct{ Status string }
	w.want(w.do("GET", issue, nil, req{cookie: c}), 200).json(t, &iss)
	if iss.Status != "resolved" {
		t.Fatalf("status = %s", iss.Status)
	}

	// 11.6 exports: copy for agent (Markdown), JSON, the issue list as CSV (recorded).
	r = w.want(w.do("GET", issue+"/export/agent", nil, req{bearer: approver}), 200)
	if !strings.HasPrefix(r.h.Get("Content-Type"), "text/markdown") || !strings.Contains(string(r.body), "# AGENTWORK-1: KeyError") ||
		!strings.Contains(string(r.body), "root cause by made-up-careful · agent") {
		t.Fatalf("markdown = %s %s", r.h.Get("Content-Type"), r.body)
	}
	var x agentwork.IssueExport
	w.want(w.do("GET", issue+"/export", nil, req{bearer: approver}), 200).json(t, &x)
	if x.Issue.ShortID != "AGENTWORK-1" || x.LatestEvent == nil || len(x.Fixes) != 1 || x.Claim == nil {
		t.Fatalf("json export = %+v", x)
	}
	r = w.want(w.do("GET", "/api/v1/issues/export?query=is:resolved&format=csv", nil, req{cookie: c}), 200)
	rows, err := csv.NewReader(bytes.NewReader(r.body)).ReadAll()
	if err != nil || len(rows) != 2 || rows[0][0] != "id" || rows[1][1] != "AGENTWORK-1" {
		t.Fatalf("csv = %v %v %s", rows, err, r.body)
	}

	// 11.4 triggers: people only (an agent without alerts:write gets 403), secret write-only, test delivery.
	hook := &awHookRecorder{}
	hs := httptest.NewServer(hook)
	defer hs.Close()
	body := map[string]any{"project": "agentwork", "name": "made-up-agent-hook", "url": hs.URL, "secret": "made-up-secret-0123456789",
		"query": "is:unresolved"}
	w.want(w.do("POST", "/api/v1/agent-triggers", body, req{bearer: fixer}), 403)
	r = w.want(w.do("POST", "/api/v1/agent-triggers", body, req{cookie: c, origin: true}), 201)
	if strings.Contains(string(r.body), "made-up-secret") {
		t.Fatal("secret returned")
	}
	var trig api.AgentTrigger
	r.json(t, &trig)
	var del api.TriggerDelivery
	w.want(w.do("POST", fmt.Sprintf("/api/v1/agent-triggers/%d/test", trig.ID), nil, req{cookie: c, origin: true}), 200).json(t, &del)
	if del.Status != "delivered" || hook.n != 1 || hook.h.Get("X-Telltale-Event") != "agent.test" {
		t.Fatalf("test delivery = %+v, %d calls", del, hook.n)
	}

	// 11.5 budgets and per-agent activity.
	var ab struct{ Agents []api.AgentBudgetRow }
	w.want(w.do("GET", "/api/v1/agents", nil, req{cookie: c}), 200).json(t, &ab)
	var row *api.AgentBudgetRow
	for i := range ab.Agents {
		if ab.Agents[i].Name == "made-up-fixer" {
			row = &ab.Agents[i]
		}
	}
	// claim + renew + link fix = 3 actions today.
	if row == nil || row.UsedToday != 3 || row.DailyBudget != 200 || row.LeftToday != 197 || row.LastActionAt == nil {
		t.Fatalf("budget row = %+v", row)
	}
	var sum api.AgentActivitySummary
	w.want(w.do("GET", fmt.Sprintf("/api/v1/agents/%d/activity", row.TokenID), nil, req{cookie: c}), 200).json(t, &sum)
	if sum.Total != 3 || len(sum.ByAction) != 3 || len(sum.ByDay) < 30 {
		t.Fatalf("summary = %+v", sum)
	}

	// Everything is in the issue timeline, agents as agents.
	seen := map[string]string{}
	for _, en := range e.timeline(c, id) {
		seen[en.Action] = en.ActorType
	}
	for action, actor := range map[string]string{"issue.claim": "agent", "issue.claim_renew": "agent", "issue.note": "agent",
		"issue.note_rate": "user", "issue.fix_link": "agent", "issue.fix_merged": "user", "issue.resolve": "user"} {
		if seen[action] != actor {
			t.Errorf("timeline %s by %q, want %s (%v)", action, seen[action], actor, seen)
		}
	}
	// The released claim and the OpenAPI ids.
	w.want(w.do("DELETE", issue+"/claim", nil, req{bearer: fixer}), 200)
	doc := string(w.want(w.do("GET", "/openapi.json", nil, req{}), 200).body)
	for _, opID := range []string{"claim-issue", "add-issue-note", "link-issue-fix", "mark-issue-fix-merged", "create-agent-trigger",
		"list-agent-budgets", "export-issue-for-agent", "export-issues"} {
		if !strings.Contains(doc, `"operationId":"`+opID+`"`) {
			t.Errorf("openapi lacks %s", opID)
		}
	}
}
