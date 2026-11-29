package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/api"
	"github.com/ketanip/telltale/internal/app"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/platform/config"
)

// All data here is made up (rule 10).

const testURL = "http://telltale.test:7419"

type env struct {
	t   *testing.T
	a   *app.App
	srv *httptest.Server
	ctx context.Context
}

func newEnv(t *testing.T) *env {
	t.Helper()
	cfg, err := config.Parse([]byte("url: " + testURL + "\ndata_dir: " + filepath.Join(t.TempDir(), "data") +
		"\ningest:\n  flush_interval: 10ms\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, err := app.OpenDB(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	a, err := app.New(ctx, cfg, "test", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.HTTP.Handler)
	t.Cleanup(func() {
		srv.Close()
		_ = a.Shutdown(ctx)
	})
	return &env{t: t, a: a, srv: srv, ctx: ctx}
}

type req struct {
	cookie string
	bearer string
	origin bool
	header map[string]string
}

type resp struct {
	code int
	h    http.Header
	body []byte
}

func (r resp) json(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
}

func (r resp) problemCode(t *testing.T) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &p)
	return p.Code
}

func (e *env) do(method, path string, body any, o req) resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	r, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if o.cookie != "" {
		r.Header.Set("Cookie", o.cookie)
	}
	if o.origin {
		r.Header.Set("Origin", testURL)
	}
	if o.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+o.bearer)
	}
	for k, v := range o.header {
		r.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{code: res.StatusCode, h: res.Header, body: b}
}

func (e *env) want(r resp, code int) resp {
	e.t.Helper()
	if r.code != code {
		e.t.Fatalf("status %d, want %d: %s", r.code, code, r.body)
	}
	return r
}

// admin signs the bootstrap admin in, changes the forced password and returns the session cookie
// (unrestricted, re-authenticated by the sign-in).
func (e *env) admin() string {
	e.t.Helper()
	tmp, err := e.a.Identity.ResetPasswordOffline(e.ctx, identity.BootstrapUsername)
	if err != nil {
		e.t.Fatal(err)
	}
	r := e.want(e.do("POST", "/api/v1/auth/sign-in", map[string]string{"username": "admin", "password": tmp}, req{}), 200)
	var sc string
	for _, c := range (&http.Response{Header: r.h}).Cookies() {
		if c.Name == "telltale_session" && c.Value != "" {
			sc = c.Name + "=" + c.Value
		}
	}
	if sc == "" {
		e.t.Fatalf("no session cookie: %v", r.h)
	}
	e.want(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": tmp, "new_password": "made-up-pass-1234"},
		req{cookie: sc, origin: true}), 204)
	return sc
}

// issue ingests one made-up event into a new project and waits for its issue; it returns the project slug.
func (e *env) issue(cookie, slug string) int64 {
	e.t.Helper()
	r := e.want(e.do("POST", "/api/v1/projects", map[string]string{"slug": slug, "name": "Made up " + slug, "platform": "python"},
		req{cookie: cookie, origin: true}), 201)
	var cp struct {
		Project struct{ ID int64 }
		Key     struct {
			PublicKey string `json:"public_key"`
			DSN       string
		}
	}
	r.json(e.t, &cp)
	if !strings.HasPrefix(cp.Key.DSN, "http://"+cp.Key.PublicKey+"@telltale.test:7419/") {
		e.t.Fatalf("dsn = %q", cp.Key.DSN)
	}
	eid := fmt.Sprintf("%032x", time.Now().UnixNano())
	ev := map[string]any{"event_id": eid, "level": "error", "platform": "python",
		"exception": map[string]any{"values": []any{map[string]any{"type": "KeyError", "value": "'sku-7'",
			"stacktrace": map[string]any{"frames": []any{map[string]any{"filename": "shop/cart.py", "function": "add_item", "in_app": true}}}}}}}
	evb, _ := json.Marshal(ev)
	body := fmt.Sprintf("{\"event_id\":%q}\n{\"type\":\"event\",\"length\":%d}\n%s\n", eid, len(evb), evb)
	hr, _ := http.NewRequest("POST", fmt.Sprintf("%s/api/%d/envelope/", e.srv.URL, cp.Project.ID), strings.NewReader(body))
	hr.Header.Set("Content-Type", "application/x-sentry-envelope")
	hr.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_client=made-up/1.0, sentry_key="+cp.Key.PublicKey)
	res, err := http.DefaultClient.Do(hr)
	if err != nil {
		e.t.Fatal(err)
	}
	rb, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		e.t.Fatalf("ingest %d %s", res.StatusCode, rb)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var id int64
		err := e.a.DB.Read().QueryRowContext(e.ctx, `SELECT id FROM issues WHERE project_id = ?`, cp.Project.ID).Scan(&id)
		if err == nil {
			return id
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("no issue: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// token creates a token through the API with the admin's session and returns its secret.
func (e *env) token(cookie string, body map[string]any) string {
	e.t.Helper()
	r := e.want(e.do("POST", "/api/v1/tokens", body, req{cookie: cookie, origin: true}), 201)
	var ct struct{ Secret string }
	r.json(e.t, &ct)
	return ct.Secret
}

type entry struct {
	ActorType  string `json:"actor_type"`
	ActorName  string `json:"actor_name"`
	Via        string `json:"via"`
	TrustLevel string `json:"trust_level"`
	Action     string `json:"action"`
	Details    map[string]any
}

func (e *env) timeline(cookie string, issueID int64) []entry {
	e.t.Helper()
	r := e.want(e.do("GET", fmt.Sprintf("/api/v1/issues/%d/activity", issueID), nil, req{cookie: cookie}), 200)
	var out struct{ Entries []entry }
	r.json(e.t, &out)
	return out.Entries
}

func TestOpenAPIDocument(t *testing.T) {
	e := newEnv(t)
	r := e.want(e.do("GET", "/openapi.json", nil, req{}), 200)
	var doc struct {
		OpenAPI string `json:"openapi"`
		Servers []struct{ URL string }
		Paths   map[string]map[string]struct {
			OperationID string `json:"operationId"`
		}
		Components struct {
			SecuritySchemes map[string]any `json:"securitySchemes"`
		}
	}
	r.json(t, &doc)
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Fatalf("openapi = %q", doc.OpenAPI)
	}
	if len(doc.Servers) != 1 || doc.Servers[0].URL != testURL {
		t.Fatalf("servers = %+v", doc.Servers)
	}
	if doc.Components.SecuritySchemes["bearer"] == nil || doc.Components.SecuritySchemes["cookie"] == nil {
		t.Fatalf("security schemes = %v", doc.Components.SecuritySchemes)
	}
	ids := map[string]bool{}
	for path, ops := range doc.Paths {
		if !strings.HasPrefix(path, api.BasePath+"/") {
			t.Errorf("path %s outside %s", path, api.BasePath)
		}
		for _, o := range ops {
			if ids[o.OperationID] {
				t.Errorf("duplicate operationId %s", o.OperationID)
			}
			ids[o.OperationID] = true
		}
	}
	for _, id := range []string{"sign-in", "whoami", "list-issues", "resolve-issue", "discard-issue", "merge-issues",
		"list-issue-events", "get-event", "add-comment", "create-token", "list-activity", "get-data-mode", "erase-end-user",
		"get-public-branding", "create-project", "create-key"} {
		if !ids[id] {
			t.Errorf("operationId %s missing", id)
		}
	}
	if strings.Contains(string(r.body), `"$schema"`) {
		t.Error("document carries $schema links")
	}
}

func TestSessionAuthOrderAndCSRF(t *testing.T) {
	e := newEnv(t)
	// No credential.
	if r := e.want(e.do("GET", "/api/v1/projects", nil, req{}), 401); r.problemCode(t) != "unauthenticated" {
		t.Fatalf("code = %s", r.body)
	}
	if ct := e.do("GET", "/api/v1/projects", nil, req{}).h.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("problem content type = %q", ct)
	}
	// Wrong password.
	if r := e.want(e.do("POST", "/api/v1/auth/sign-in", map[string]string{"username": "admin", "password": "not-it"}, req{}), 401); r.problemCode(t) != "invalid_credentials" {
		t.Fatalf("code = %s", r.body)
	}
	tmp, err := e.a.Identity.ResetPasswordOffline(e.ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	r := e.want(e.do("POST", "/api/v1/auth/sign-in", map[string]string{"username": "admin", "password": tmp}, req{}), 200)
	cookie := ""
	for _, c := range (&http.Response{Header: r.h}).Cookies() {
		if c.Name == "telltale_session" {
			cookie = c.Name + "=" + c.Value
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Fatalf("cookie flags: %+v", c)
			}
		}
	}
	// Restricted session: whoami works and names the restriction; everything else answers 403.
	var who struct {
		Kind        string
		Restriction string
		User        struct{ Username string }
	}
	e.want(e.do("GET", "/api/v1/auth/whoami", nil, req{cookie: cookie}), 200).json(t, &who)
	if who.Kind != "session" || who.Restriction != "password_change" || who.User.Username != "admin" {
		t.Fatalf("whoami = %+v", who)
	}
	if r := e.want(e.do("GET", "/api/v1/projects", nil, req{cookie: cookie}), 403); r.problemCode(t) != "password_change" {
		t.Fatalf("restricted code = %s", r.body)
	}
	// CSRF: an unsafe request with the cookie but no matching Origin is refused before anything else.
	body := map[string]string{"current_password": tmp, "new_password": "made-up-pass-1234"}
	if r := e.want(e.do("POST", "/api/v1/auth/password", body, req{cookie: cookie}), 403); !strings.Contains(string(r.body), "bad_origin") {
		t.Fatalf("csrf = %s", r.body)
	}
	if r := e.want(e.do("POST", "/api/v1/auth/password", body, req{cookie: cookie, header: map[string]string{"Origin": "http://evil.example"}}), 403); !strings.Contains(string(r.body), "bad_origin") {
		t.Fatalf("csrf = %s", r.body)
	}
	e.want(e.do("POST", "/api/v1/auth/password", body, req{cookie: cookie, origin: true}), 204)
	e.want(e.do("GET", "/api/v1/projects", nil, req{cookie: cookie}), 200)
	// Session-only operation and the data mode endpoint.
	var dm struct {
		Mode  string
		Modes []struct{ Mode string }
	}
	e.want(e.do("GET", "/api/v1/data-mode", nil, req{cookie: cookie}), 200).json(t, &dm)
	if dm.Mode != "none" || len(dm.Modes) != 4 {
		t.Fatalf("data mode = %+v", dm)
	}
	// Sign-out ends the session.
	e.want(e.do("POST", "/api/v1/auth/sign-out", nil, req{cookie: cookie, origin: true}), 204)
	e.want(e.do("GET", "/api/v1/projects", nil, req{cookie: cookie}), 401)
}

func TestIssueWorkflowWithSessionRecordsUserActor(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	id := e.issue(c, "web-shop")

	var list struct {
		Issues []struct {
			ID      int64
			ShortID string `json:"short_id"`
		}
	}
	e.want(e.do("GET", "/api/v1/issues?query=is:unresolved&project=web-shop", nil, req{cookie: c}), 200).json(t, &list)
	if len(list.Issues) != 1 || list.Issues[0].ShortID != "WEB-SHOP-1" {
		t.Fatalf("list = %+v", list)
	}
	if r := e.want(e.do("GET", "/api/v1/issues?query=is:bogus", nil, req{cookie: c}), 400); r.problemCode(t) != "invalid_query" {
		t.Fatalf("bad query = %s", r.body)
	}
	var ch struct {
		Changed bool
		Issue   struct{ Status, Resolution string }
	}
	e.want(e.do("POST", "/api/v1/issues/web-shop-1/resolve", map[string]string{}, req{cookie: c, origin: true}), 200).json(t, &ch)
	if !ch.Changed || ch.Issue.Status != "resolved" || ch.Issue.Resolution != "now" {
		t.Fatalf("resolve = %+v", ch)
	}
	var counts struct{ Unresolved, Resolved int64 }
	e.want(e.do("GET", "/api/v1/issues/counts", nil, req{cookie: c}), 200).json(t, &counts)
	if counts.Resolved != 1 || counts.Unresolved != 0 {
		t.Fatalf("counts = %+v", counts)
	}
	var ev struct {
		EventID string `json:"event_id"`
		Payload map[string]any
	}
	e.want(e.do("GET", fmt.Sprintf("/api/v1/issues/%d/events/latest", id), nil, req{cookie: c}), 200).json(t, &ev)
	if ev.Payload["platform"] != "python" {
		t.Fatalf("latest event = %+v", ev)
	}
	e.want(e.do("GET", fmt.Sprintf("/api/v1/issues/%d/events/%s", id, ev.EventID), nil, req{cookie: c}), 200)
	var events struct{ Events []struct{} }
	e.want(e.do("GET", fmt.Sprintf("/api/v1/issues/%d/events", id), nil, req{cookie: c}), 200).json(t, &events)
	if len(events.Events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	found := false
	for _, en := range e.timeline(c, id) {
		if en.Action == "issue.resolve" {
			found = en.ActorType == "user" && en.ActorName == "admin" && en.Via == "ui"
		}
	}
	if !found {
		t.Fatalf("no issue.resolve by admin via ui: %+v", e.timeline(c, id))
	}
	e.want(e.do("GET", "/api/v1/issues/WEB-SHOP-99", nil, req{cookie: c}), 404)
}

func TestTokenRules(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	id := e.issue(c, "api")
	resolve := fmt.Sprintf("/api/v1/issues/%d/resolve", id)
	unresolve := fmt.Sprintf("/api/v1/issues/%d/unresolve", id)

	readOnly := e.token(c, map[string]any{"kind": "agent", "name": "made-up-reader", "scopes": []string{"issues:write"}, "trust_level": "read_only"})
	approval := e.token(c, map[string]any{"kind": "agent", "name": "made-up-proposer", "scopes": []string{"issues:write", "comments:write"}})
	full := e.token(c, map[string]any{"kind": "agent", "name": "made-up-fixer", "scopes": []string{"issues:write"}, "trust_level": "full"})
	apiTok := e.token(c, map[string]any{"kind": "api", "name": "made-up-deploy", "scopes": []string{"issues:write"}})
	narrow := e.token(c, map[string]any{"kind": "agent", "name": "made-up-narrow", "scopes": []string{"projects:read"}, "trust_level": "full"})
	slow := e.token(c, map[string]any{"kind": "api", "name": "made-up-slow", "scopes": []string{"issues:read"}, "rate_limit_per_minute": 1})

	// Bad and unknown tokens.
	if r := e.want(e.do("GET", "/api/v1/issues", nil, req{bearer: "tt_api_nope"}), 401); r.problemCode(t) != "invalid_token" {
		t.Fatalf("bad token = %s", r.body)
	}
	// Scope check.
	if r := e.want(e.do("GET", "/api/v1/issues", nil, req{bearer: narrow}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("scope = %s", r.body)
	}
	// Session-only operations refuse tokens.
	if r := e.want(e.do("POST", "/api/v1/tokens", map[string]any{"kind": "api", "name": "x", "scopes": []string{"issues:read"}},
		req{bearer: apiTok}), 403); r.problemCode(t) != "session_required" {
		t.Fatalf("session only = %s", r.body)
	}
	// Rate limit: 1 per minute.
	e.want(e.do("GET", "/api/v1/issues", nil, req{bearer: slow}), 200)
	if r := e.want(e.do("GET", "/api/v1/issues", nil, req{bearer: slow}), 429); r.h.Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}

	// read_only agent reads but never writes.
	e.want(e.do("GET", "/api/v1/issues", nil, req{bearer: readOnly}), 200)
	if r := e.want(e.do("POST", resolve, map[string]string{}, req{bearer: readOnly}), 403); r.problemCode(t) != "read_only" {
		t.Fatalf("read only = %s", r.body)
	}
	// Agents never discard or delete, even with full trust.
	if r := e.want(e.do("POST", fmt.Sprintf("/api/v1/issues/%d/discard", id), nil, req{bearer: full}), 403); r.problemCode(t) != "agent_forbidden" {
		t.Fatalf("discard = %s", r.body)
	}
	if r := e.want(e.do("DELETE", fmt.Sprintf("/api/v1/issues/%d", id), nil, req{bearer: full}), 403); r.problemCode(t) != "agent_forbidden" {
		t.Fatalf("delete = %s", r.body)
	}
	// Approval agent: state changes become proposals (202); comments go straight through.
	if r := e.want(e.do("POST", resolve, map[string]string{}, req{bearer: approval}), 202); !strings.Contains(string(r.body), `"approval_required"`) {
		t.Fatalf("approval = %s", r.body)
	}
	var cm struct {
		AuthorType string `json:"author_type"`
		AuthorName string `json:"author_name"`
	}
	e.want(e.do("POST", fmt.Sprintf("/api/v1/issues/%d/comments", id), map[string]string{"body": "Looks like a missing key."},
		req{bearer: approval}), 201).json(t, &cm)
	if cm.AuthorType != "agent" || cm.AuthorName != "made-up-proposer" {
		t.Fatalf("comment = %+v", cm)
	}

	// Full agent resolves through the CLI header; the API token unresolves as its creator.
	e.want(e.do("POST", resolve, map[string]string{}, req{bearer: full, header: map[string]string{api.ViaHeader: "cli"}}), 200)
	e.want(e.do("POST", unresolve, nil, req{bearer: apiTok}), 200)
	var sawAgent, sawUser bool
	for _, en := range e.timeline(c, id) {
		switch en.Action {
		case "issue.resolve":
			sawAgent = en.ActorType == "agent" && en.ActorName == "made-up-fixer" && en.Via == "cli" && en.TrustLevel == "full"
		case "issue.unresolve":
			sawUser = en.ActorType == "user" && en.ActorName == "admin" && en.Via == "api"
		}
	}
	if !sawAgent || !sawUser {
		t.Fatalf("timeline actors wrong: %+v", e.timeline(c, id))
	}
	// The org-wide log filters by actor type.
	var log struct{ Entries []entry }
	e.want(e.do("GET", "/api/v1/activity?actor_type=agent", nil, req{cookie: c}), 200).json(t, &log)
	if len(log.Entries) == 0 {
		t.Fatal("no agent entries")
	}
	for _, en := range log.Entries {
		if en.ActorType != "agent" {
			t.Fatalf("actor_type filter ignored: %+v", en)
		}
	}
	// Activity needs activity:read for tokens.
	e.want(e.do("GET", "/api/v1/activity", nil, req{bearer: apiTok}), 403)
	// whoami for a token.
	var who struct {
		Kind  string
		Token struct{ Name string }
	}
	e.want(e.do("GET", "/api/v1/auth/whoami", nil, req{bearer: full}), 200).json(t, &who)
	if who.Kind != "agent_token" || who.Token.Name != "made-up-fixer" {
		t.Fatalf("whoami = %+v", who)
	}
}

type stubProposer struct{ got []api.Proposal }

func (s *stubProposer) Propose(_ context.Context, p api.Proposal) (api.ProposalReceipt, error) {
	s.got = append(s.got, p)
	return api.ProposalReceipt{ID: 41}, nil
}

func TestApprovalAgentWriteBecomesProposal(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	id := e.issue(c, "worker")
	approval := e.token(c, map[string]any{"kind": "agent", "name": "made-up-proposer", "scopes": []string{"issues:write"}})

	// A second API on the same services, with a Proposer (task 5.6 wires the real one).
	cfg, _ := config.Parse([]byte("url: " + testURL + "\ndata_dir: " + t.TempDir()))
	stub := &stubProposer{}
	a2, err := api.New(api.Deps{Config: cfg, Version: "test", Identity: e.a.Identity, Tokens: e.a.Tokens, Workflow: e.a.Workflow,
		Search: e.a.Search, Issues: e.a.Issues, Eraser: e.a.Eraser, Activity: e.a.Activity, Projects: e.a.Projects,
		DSN: func(string, int64) (string, error) { return "", nil }, Proposer: stub})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a2.Mount(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	r, _ := http.NewRequest("POST", fmt.Sprintf("%s/api/v1/issues/%d/resolve", srv.URL, id), strings.NewReader(`{"resolution":"in_next_release"}`))
	r.Header.Set("Authorization", "Bearer "+approval)
	r.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted || !strings.Contains(string(b), `"proposal_id":41`) {
		t.Fatalf("proposal = %d %s", res.StatusCode, b)
	}
	if len(stub.got) != 1 || stub.got[0].OperationID != "resolve-issue" || stub.got[0].Action != "issue.resolve" ||
		stub.got[0].PathParams["issue"] != fmt.Sprint(id) || !strings.Contains(string(stub.got[0].Body), "in_next_release") ||
		stub.got[0].Actor.Type != "agent" {
		t.Fatalf("proposal = %+v", stub.got)
	}
	// Nothing changed.
	var iss struct{ Status string }
	e.want(e.do("GET", fmt.Sprintf("/api/v1/issues/%d", id), nil, req{cookie: c}), 200).json(t, &iss)
	if iss.Status != "unresolved" {
		t.Fatalf("status after proposal = %s", iss.Status)
	}
}

func TestPublicBrandingAndMembers(t *testing.T) {
	e := newEnv(t)
	c := e.admin()
	var pb struct {
		AppName string `json:"app_name"`
	}
	e.want(e.do("GET", "/api/v1/public/branding", nil, req{}), 200).json(t, &pb)
	if pb.AppName != identity.DefaultAppName {
		t.Fatalf("public branding = %+v", pb)
	}
	e.want(e.do("GET", "/api/v1/public/branding/favicon", nil, req{}), 404)

	var nm struct {
		Member            struct{ ID int64 }
		TemporaryPassword string `json:"temporary_password"`
	}
	e.want(e.do("POST", "/api/v1/members", map[string]string{"username": "made-up-member", "role": "member"},
		req{cookie: c, origin: true}), 201).json(t, &nm)
	if nm.TemporaryPassword == "" || nm.Member.ID == 0 {
		t.Fatalf("create member = %+v", nm)
	}
	if r := e.want(e.do("POST", "/api/v1/members", map[string]string{"username": "made-up-member", "role": "member"},
		req{cookie: c, origin: true}), 409); r.problemCode(t) != "username_taken" {
		t.Fatalf("dup = %s", r.body)
	}
	var ms struct{ Members []struct{ Username string } }
	e.want(e.do("GET", "/api/v1/members", nil, req{cookie: c}), 200).json(t, &ms)
	if len(ms.Members) != 2 {
		t.Fatalf("members = %+v", ms)
	}
	// The last admin cannot be demoted.
	var who struct{ User struct{ ID int64 } }
	e.want(e.do("GET", "/api/v1/auth/whoami", nil, req{cookie: c}), 200).json(t, &who)
	if r := e.want(e.do("PATCH", fmt.Sprintf("/api/v1/members/%d", who.User.ID), map[string]string{"role": "member"},
		req{cookie: c, origin: true}), 409); r.problemCode(t) != "last_admin" {
		t.Fatalf("last admin = %s", r.body)
	}
}

// TestSecureCookieScheme: with an https url the session cookie (and its OpenAPI scheme) is __Host-.
func TestSecureCookieScheme(t *testing.T) {
	e := newEnv(t)
	cfg, err := config.Parse([]byte("url: https://telltale.test\ndata_dir: " + t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := api.New(api.Deps{Config: cfg, Version: "test", Identity: e.a.Identity, Tokens: e.a.Tokens, Workflow: e.a.Workflow,
		Search: e.a.Search, Issues: e.a.Issues, Eraser: e.a.Eraser, Activity: e.a.Activity, Projects: e.a.Projects,
		DSN: func(string, int64) (string, error) { return "", nil }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a2.Mount(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	res, err := http.Get(srv.URL + "/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(b), `"name":"__Host-telltale_session"`) {
		t.Fatalf("%d: cookie scheme not __Host-: %.300s", res.StatusCode, b)
	}
}

// TestIPAllowlistComesFirst: outside auth.ip_allowlist every API request is refused before credentials.
func TestIPAllowlistComesFirst(t *testing.T) {
	e := newEnv(t)
	cfg, err := config.Parse([]byte("url: " + testURL + "\ndata_dir: " + t.TempDir() + "\nauth:\n  ip_allowlist: [\"10.0.0.0/8\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := api.New(api.Deps{Config: cfg, Version: "test", Identity: e.a.Identity, Tokens: e.a.Tokens, Workflow: e.a.Workflow,
		Search: e.a.Search, Issues: e.a.Issues, Eraser: e.a.Eraser, Activity: e.a.Activity, Projects: e.a.Projects,
		DSN: func(string, int64) (string, error) { return "", nil }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a2.Mount(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	r, _ := http.NewRequest("POST", srv.URL+"/api/v1/auth/sign-in", strings.NewReader(`{"username":"admin","password":"x"}`))
	r.Header.Set("Authorization", "Bearer tt_api_nope")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 403 || !strings.Contains(string(b), `"code":"ip_not_allowed"`) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}
