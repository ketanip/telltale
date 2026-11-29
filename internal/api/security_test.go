package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Regression tests of the v1 security review (docs/security/2026-11-29-v1-review.md). All data is made up.

// signIn signs a new person in with their temporary password, changes it and returns the session cookie
// (re-authenticated by the sign-in).
func (e *env) signIn(username, temp string) string {
	e.t.Helper()
	r := e.want(e.do("POST", "/api/v1/auth/sign-in", map[string]string{"username": username, "password": temp}, req{}), 200)
	var sc string
	for _, c := range (&http.Response{Header: r.h}).Cookies() {
		if c.Name == "telltale_session" && c.Value != "" {
			sc = c.Name + "=" + c.Value
		}
	}
	if sc == "" {
		e.t.Fatalf("no session cookie: %v", r.h)
	}
	e.want(e.do("POST", "/api/v1/auth/password", map[string]string{"current_password": temp, "new_password": "made-up-pass-5678"},
		req{cookie: sc, origin: true}), 204)
	return sc
}

// member creates a person with role and returns their id and session cookie.
func (e *env) member(adminCookie, username, role string) (int64, string) {
	e.t.Helper()
	var nm struct {
		Member            struct{ ID int64 }
		TemporaryPassword string `json:"temporary_password"`
	}
	e.want(e.do("POST", "/api/v1/members", map[string]string{"username": username, "role": role},
		req{cookie: adminCookie, origin: true}), 201).json(e.t, &nm)
	return nm.Member.ID, e.signIn(username, nm.TemporaryPassword)
}

// S1: a member cannot use an API token to do what only admins may do in the UI.
func TestSecurityMemberTokenCannotRunAdminOperations(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	pid := e.project(adm, "made-up-shop")
	_, mem := e.member(adm, "made-up-member", "member")

	// The session itself is refused…
	if r := e.want(e.do("POST", "/api/v1/projects", map[string]string{"slug": "made-up-x", "name": "X", "platform": "python"},
		req{cookie: mem, origin: true}), 403); r.problemCode(t) != "admin_required" {
		t.Fatalf("member session = %s", r.body)
	}
	// …and so is the member's token, whatever scopes it holds.
	tok := e.token(mem, map[string]any{"kind": "api", "name": "made-up ci", "scopes": []string{"projects:write", "alerts:write"}})
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/projects", map[string]string{"slug": "made-up-y", "name": "Y", "platform": "python"}},
		{"POST", fmt.Sprintf("/api/v1/projects/%d/keys", pid), map[string]string{"label": "made-up"}},
		{"POST", "/api/v1/notification-channels", map[string]any{"kind": "webhook", "name": "made-up",
			"settings": map[string]string{"url": "https://hooks.example.com/made-up", "signing_secret": "made-up-signing-secret-2"}}},
	} {
		if r := e.want(e.do(c.method, c.path, c.body, req{bearer: tok}), 403); r.problemCode(t) != "admin_required" {
			t.Fatalf("%s %s with a member's token = %d %s", c.method, c.path, r.code, r.body)
		}
	}
	// Ordinary member work still goes through.
	e.want(e.do("GET", "/api/v1/projects", nil, req{bearer: tok}), 200)
}

// S1: an admin's tokens lose admin rights at once when the admin is demoted (no cache delay).
func TestSecurityDemotedAdminTokensLoseAdminRights(t *testing.T) {
	e := newEnv(t)
	adm := e.admin()
	id2, adm2 := e.member(adm, "made-up-admin-two", "admin")
	tok := e.token(adm2, map[string]any{"kind": "api", "name": "made-up admin ci", "scopes": []string{"admin"}})
	e.want(e.do("GET", "/api/v1/tokens", nil, req{bearer: tok}), 200)
	e.want(e.do("POST", "/api/v1/projects", map[string]string{"slug": "made-up-a", "name": "A", "platform": "python"},
		req{bearer: tok}), 201)

	e.want(e.do("PATCH", fmt.Sprintf("/api/v1/members/%d", id2), map[string]string{"role": "member"},
		req{cookie: adm, origin: true}), 200)

	if r := e.want(e.do("GET", "/api/v1/tokens", nil, req{bearer: tok}), 403); r.problemCode(t) != "missing_scope" {
		t.Fatalf("list tokens after demotion = %s", r.body)
	}
	if r := e.want(e.do("POST", "/api/v1/projects", map[string]string{"slug": "made-up-b", "name": "B", "platform": "python"},
		req{bearer: tok}), 403); r.problemCode(t) != "missing_scope" && r.problemCode(t) != "admin_required" {
		t.Fatalf("create project after demotion = %s", r.body)
	}
}

// S3: a cross-site, cookie-less sign-in (login CSRF) is refused; clients without Origin still sign in.
func TestSecurityCrossSiteSignInRefused(t *testing.T) {
	e := newEnv(t)
	body := map[string]string{"username": "admin", "password": "not-it"}
	for _, origin := range []string{"http://evil.example", "null"} {
		if r := e.want(e.do("POST", "/api/v1/auth/sign-in", body, req{header: map[string]string{"Origin": origin}}), 403); r.problemCode(t) != "bad_origin" {
			t.Fatalf("Origin %s: %s", origin, r.body)
		}
	}
	e.want(e.do("POST", "/api/v1/auth/sign-in", body, req{origin: true}), 401)
	e.want(e.do("POST", "/api/v1/auth/sign-in", body, req{}), 401)
}

// S4: security headers on the UI and the API.
func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/issues", "/api/v1/public/branding", "/healthz"} {
		r := e.do("GET", p, nil, req{})
		if r.h.Get("X-Content-Type-Options") != "nosniff" || r.h.Get("X-Frame-Options") != "DENY" ||
			r.h.Get("Referrer-Policy") == "" {
			t.Errorf("%s headers = %v", p, r.h)
		}
		if r.h.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s: HSTS on an http:// url", p)
		}
	}
	if r := e.do("GET", "/", nil, req{}); r.code == 200 {
		csp := r.h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "script-src 'self' 'sha256-") ||
			strings.Contains(csp, "unsafe-eval") {
			t.Errorf("index CSP = %q", csp)
		}
	}
}
