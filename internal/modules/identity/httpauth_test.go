package identity

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestCookieConfig(t *testing.T) {
	c, err := NewCookieConfig("https://telltale.example.com")
	if err != nil || c.Name != "__Host-telltale_session" || !c.Secure {
		t.Fatalf("https = %+v %v", c, err)
	}
	w := httptest.NewRecorder()
	c.Set(w, NewSession{Token: "tok"})
	h := w.Header().Get("Set-Cookie")
	for _, want := range []string{"__Host-telltale_session=tok", "Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(h, want) {
			t.Errorf("cookie %q missing %q", h, want)
		}
	}
	if strings.Contains(h, "Domain") {
		t.Errorf("cookie has a Domain: %q", h)
	}
	c, _ = NewCookieConfig("http://localhost:7419")
	if c.Name != "telltale_session" || c.Secure {
		t.Fatalf("http = %+v", c)
	}
	w = httptest.NewRecorder()
	c.Clear(w)
	if h := w.Header().Get("Set-Cookie"); !strings.Contains(h, "Max-Age=0") || strings.Contains(h, "Secure") {
		t.Fatalf("clear = %q", h)
	}
}

func TestCheckOrigin(t *testing.T) {
	base := "https://telltale.example.com"
	req := func(method string, hdr ...string) *http.Request {
		r := httptest.NewRequest(method, base+"/api/x", nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		return r
	}
	cases := []struct {
		r  *http.Request
		ok bool
	}{
		{req("GET"), true},
		{req("POST", "Origin", "https://telltale.example.com"), true},
		{req("POST", "Origin", "https://TELLTALE.example.com"), true},
		{req("POST", "Origin", "https://evil.example"), false},
		{req("POST", "Origin", "http://telltale.example.com"), false},
		{req("DELETE", "Origin", "https://telltale.example.com:8443"), false},
		{req("POST", "Referer", "https://telltale.example.com/settings"), true},
		{req("POST", "Origin", "null", "Referer", "https://evil.example/"), false},
		{req("PUT"), false},
	}
	for i, c := range cases {
		if err := CheckOrigin(c.r, base); (err == nil) != c.ok {
			t.Errorf("case %d (%s %v): err = %v", i, c.r.Method, c.r.Header, err)
		}
	}
}

func TestSessionMiddlewareAndCSRF(t *testing.T) {
	e := newEnv(t)
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	tok := mustToken(t, e, "jdoe", "jdoe password 1")
	cookie, _ := NewCookieConfig("https://telltale.example.com")
	var seen *Session
	h := CSRF("https://telltale.example.com", cookie)(e.svc.SessionMiddleware(cookie)(RequireSession(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = SessionFrom(r.Context()) }))))

	do := func(method, token, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://telltale.example.com/api/x", nil)
		if token != "" {
			r.AddCookie(&http.Cookie{Name: cookie.Name, Value: token})
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := do("GET", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie = %d", w.Code)
	}
	if w := do("GET", tok, ""); w.Code != http.StatusOK || seen == nil || seen.User.Username != "jdoe" || seen.Via != "ui" {
		t.Fatalf("cookie = %d %+v", w.Code, seen)
	}
	if w := do("POST", tok, "https://evil.example"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "bad_origin") {
		t.Fatalf("cross-site POST = %d %s", w.Code, w.Body)
	}
	if w := do("POST", tok, "https://telltale.example.com"); w.Code != http.StatusOK {
		t.Fatalf("same-origin POST = %d", w.Code)
	}
	w := do("GET", "bogus", "")
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("bad cookie = %d %q", w.Code, w.Header().Get("Set-Cookie"))
	}
	// A restricted session is refused by RequireSession with its code.
	_, temp, _ := e.svc.CreateUser(ctx, cli, NewUser{Username: "newbie", Role: RoleMember})
	ntok := mustToken(t, e, "newbie", temp)
	if w := do("GET", ntok, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "password_change") {
		t.Fatalf("restricted = %d %s", w.Code, w.Body)
	}
}

func TestClientIPAndAllowlist(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.5:4444"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	if ip := ClientIP(r, trusted); ip.String() != "203.0.113.5" {
		t.Fatalf("untrusted peer: XFF believed: %s", ip)
	}
	r.RemoteAddr = "10.1.1.1:4444"
	r.Header.Set("X-Forwarded-For", "198.51.100.66, 198.51.100.1, 10.2.2.2")
	if ip := ClientIP(r, trusted); ip.String() != "198.51.100.1" {
		t.Fatalf("trusted chain = %s", ip)
	}

	allow := []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := IPAllowlist(allow, func(r *http.Request) netip.Addr { return ClientIP(r, trusted) })(ok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("allowed = %d", w.Code)
	}
	r.RemoteAddr = "203.0.113.5:1"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("blocked = %d", w.Code)
	}
	// An empty list lets everyone through.
	w = httptest.NewRecorder()
	IPAllowlist(nil, func(*http.Request) netip.Addr { return netip.Addr{} })(ok).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("empty list = %d", w.Code)
	}
}
