package ingest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return m
}

func TestRoutes(t *testing.T) {
	e := newEnv(t)
	body := eventEnvelope()
	for _, path := range []string{"/api/1/envelope/", "/api/1/envelope"} {
		if w := e.post(path, authHdr(), body); w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/api/abc/envelope/", "/api/0/envelope/", "/api/-1/envelope/", "/api/1/store/", "/api/1/envelope/x", "/api/1/envelopes/"} {
		w := e.post(path, authHdr(), body)
		if w.Code != 404 {
			t.Fatalf("%s: %d, want 404", path, w.Code)
		}
	}
	w := e.do(httptest.NewRequest(http.MethodGet, "/api/1/envelope/", nil))
	if w.Code != 405 || w.Header().Get("Allow") != "POST, OPTIONS" {
		t.Fatalf("GET: %d Allow=%q", w.Code, w.Header().Get("Allow"))
	}
	if decodeBody(t, w)["detail"] == nil {
		t.Fatal("405 without detail")
	}
}

func TestPathPrefix(t *testing.T) {
	e := newEnv(t, func(_ *Deps, o *Options) { o.PathPrefix = "/telltale/" })
	if w := e.post("/telltale/api/1/envelope/", authHdr(), eventEnvelope()); w.Code != 200 {
		t.Fatalf("prefixed: %d", w.Code)
	}
	if w := e.post("/api/1/envelope/", authHdr(), eventEnvelope()); w.Code != 404 {
		t.Fatalf("unprefixed: %d", w.Code)
	}
}

func TestResponseBodies(t *testing.T) {
	e := newEnv(t)
	w := e.post("/api/1/envelope/", authHdr(), envelope(`{"event_id":"9EC79C33-EC99-42AB-8353-589FCB2E04DC"}`, `{"type":"event"}`, `{}`))
	if got := decodeBody(t, w); w.Code != 200 || got["id"] != "9ec79c33ec9942ab8353589fcb2e04dc" || len(got) != 1 {
		t.Fatalf("%d %v", w.Code, got)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatal("content type")
	}
	// No event_id → {}; header-only envelope → 200 {}.
	for _, b := range [][]byte{envelope(`{}`, `{"type":"session"}`, `{}`), []byte("{}\n")} {
		w := e.post("/api/1/envelope/", authHdr(), b)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "{}" {
			t.Fatalf("%d %q", w.Code, w.Body.String())
		}
	}
	// Invalid header event_id → 400.
	w = e.post("/api/1/envelope/", authHdr(), envelope(`{"event_id":"nope"}`, `{"type":"event"}`, `{}`))
	if w.Code != 400 || w.Header().Get("X-Sentry-Error") != "invalid event_id" || decodeBody(t, w)["detail"] != "invalid event_id" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	// Empty body.
	w = e.post("/api/1/envelope/", authHdr(), nil)
	if w.Code != 400 || w.Header().Get("X-Sentry-Error") != "empty envelope" {
		t.Fatalf("empty: %d %q", w.Code, w.Header().Get("X-Sentry-Error"))
	}
	// Framing error: nothing enqueued, no outcomes.
	e.queue.reset()
	e.outcomes.reset()
	w = e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `{}`, `{"type":"session","length":99}`, `{}`))
	if w.Code != 400 || e.queue.last() != nil || e.outcomes.last() != nil {
		t.Fatalf("framing: %d, queue %v", w.Code, e.queue.last())
	}
}

func TestAuthPrecedenceAndErrors(t *testing.T) {
	other := "fedcba9876543210fedcba9876543210"
	e := newEnv(t)
	e.keys.add(other, KeyInfo{KeyID: 12, ProjectID: 2, KeyEnabled: true, ProjectEnabled: true})
	e.keys.add("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", KeyInfo{KeyID: 13, ProjectID: 1, KeyEnabled: false, ProjectEnabled: true})
	e.keys.add("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", KeyInfo{KeyID: 14, ProjectID: 3, KeyEnabled: true, ProjectEnabled: false})
	body := eventEnvelope()
	tests := []struct {
		name   string
		path   string
		hdr    map[string]string
		body   []byte
		status int
		detail string
		keyID  int64
	}{
		{"x-sentry-auth", "/api/1/envelope/", map[string]string{"X-Sentry-Auth": "Sentry sentry_version=7, sentry_key=" + testKey}, body, 200, "", 11},
		{"scheme case-insensitive, quoted", "/api/1/envelope/", map[string]string{"X-Sentry-Auth": `sentry  sentry_key="` + strings.ToUpper(testKey) + `" , sentry_client=x/1`}, body, 200, "", 11},
		{"authorization header", "/api/1/envelope/", map[string]string{"Authorization": "Sentry sentry_key=" + testKey}, body, 200, "", 11},
		{"bearer authorization ignored", "/api/1/envelope/?sentry_key=" + testKey, map[string]string{"Authorization": "Bearer xyz"}, body, 200, "", 11},
		{"query", "/api/1/envelope/?sentry_version=7&sentry_key=" + testKey + "&sentry_client=sentry.javascript.node%2F11.20.0", nil, body, 200, "", 11},
		{"header wins over query", "/api/1/envelope/?sentry_key=" + other, map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + testKey}, body, 200, "", 11},
		{"dsn header (tunnel)", "/api/1/envelope/", nil, envelope(`{"dsn":"https://`+testKey+`@other.example.com/1"}`, `{"type":"event"}`, `{}`), 200, "", 11},
		{"dsn with secret and path", "/api/1/envelope/", nil, envelope(`{"dsn":"https://`+testKey+`:s3@h.example.com/sub/1"}`, `{"type":"event"}`, `{}`), 200, "", 11},
		{"dsn ignored when transport auth won", "/api/1/envelope/", authHdr(), envelope(`{"dsn":"https://`+other+`@h/2"}`, `{"type":"event"}`, `{}`), 200, "", 11},
		{"no key", "/api/1/envelope/", nil, body, 401, "missing authentication", 0},
		{"malformed key", "/api/1/envelope/", map[string]string{"X-Sentry-Auth": "Sentry sentry_key=xyz"}, body, 401, "invalid key", 0},
		{"unknown key", "/api/1/envelope/?sentry_key=cccccccccccccccccccccccccccccccc", nil, body, 401, "invalid key", 0},
		{"unparseable dsn", "/api/1/envelope/", nil, envelope(`{"dsn":"::nope"}`, `{"type":"event"}`, `{}`), 401, "invalid key", 0},
		{"key disabled", "/api/1/envelope/?sentry_key=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil, body, 403, "key disabled", 0},
		{"project mismatch", "/api/1/envelope/?sentry_key=" + other, nil, body, 403, "project id mismatch", 0},
		{"project disabled", "/api/3/envelope/?sentry_key=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", nil, body, 403, "project disabled", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e.queue.reset()
			w := e.post(tc.path, tc.hdr, tc.body)
			if w.Code != tc.status {
				t.Fatalf("status %d (%s), want %d", w.Code, w.Body.String(), tc.status)
			}
			if tc.detail != "" {
				if w.Header().Get("X-Sentry-Error") != tc.detail || decodeBody(t, w)["detail"] != tc.detail {
					t.Fatalf("detail %q / %s, want %q", w.Header().Get("X-Sentry-Error"), w.Body.String(), tc.detail)
				}
				if e.queue.last() != nil {
					t.Fatal("enqueued on auth failure")
				}
				return
			}
			u := e.queue.last()
			if len(u) != 1 || u[0].Meta().KeyID != tc.keyID {
				t.Fatalf("units %v", u)
			}
		})
	}
}

func TestSentryClientRecorded(t *testing.T) {
	e := newEnv(t)
	e.post("/api/1/envelope/", map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + testKey + ", sentry_client=sentry.python/3.0.1"}, eventEnvelope())
	if u := e.queue.last(); len(u) != 1 || u[0].Meta().SentryClient != "sentry.python/3.0.1" {
		t.Fatalf("units %v", u)
	}
}

func TestCORS(t *testing.T) {
	e := newEnv(t)
	e.keys.add(testKey, KeyInfo{KeyID: 11, ProjectID: 1, KeyEnabled: true, ProjectEnabled: true,
		AllowedOrigins: []string{"https://app.example.com", "*.example.org", "localhost"}})
	preflight := func(origin string, reqHeaders string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodOptions, "/api/1/envelope/", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("Access-Control-Request-Method", "POST")
		if reqHeaders != "" {
			r.Header.Set("Access-Control-Request-Headers", reqHeaders)
		}
		return e.do(r)
	}
	w := preflight("https://app.example.com", "x-sentry-auth, X-Custom-Thing, bad header!")
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("allowed preflight: %d %v", w.Code, w.Header())
	}
	ah := w.Header().Get("Access-Control-Allow-Headers")
	if !strings.Contains(ah, "x-custom-thing") || strings.Contains(ah, "bad") || !strings.Contains(ah, "sentry-trace") {
		t.Fatalf("allow headers %q", ah)
	}
	if w := preflight("https://evil.example.net", ""); w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed preflight: %d ACAO=%q", w.Code, w.Header().Get("Access-Control-Allow-Origin"))
	}
	// Unknown project: answered as for "*".
	r := httptest.NewRequest(http.MethodOptions, "/api/999/envelope/", nil)
	r.Header.Set("Origin", "https://anything.example")
	if w := e.do(r); w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "https://anything.example" {
		t.Fatalf("unknown project preflight: %v", w.Header())
	}

	cases := []struct {
		origin, referer string
		status          int
	}{
		{"https://app.example.com", "", 200},
		{"https://APP.example.com:443", "", 200},
		{"http://app.example.com", "", 403},
		{"https://app.example.com:8443", "", 403},
		{"https://a.b.example.org", "", 200},
		{"https://example.org", "", 403},
		{"http://localhost:5173", "", 200},
		{"null", "", 403},
		{"", "https://app.example.com/page?q=1", 200},
		{"", "https://evil.example.net/", 403},
		{"", "", 200},
	}
	for _, c := range cases {
		h := authHdr()
		if c.origin != "" {
			h["Origin"] = c.origin
		}
		if c.referer != "" {
			h["Referer"] = c.referer
		}
		w := e.post("/api/1/envelope/", h, eventEnvelope())
		if w.Code != c.status {
			t.Errorf("origin %q referer %q: %d, want %d", c.origin, c.referer, w.Code, c.status)
		}
		if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "retry-after") || !strings.Contains(strings.Join(w.Header().Values("Vary"), ","), "Origin") {
			t.Errorf("origin %q: CORS headers %v", c.origin, w.Header())
		}
		if c.status == 200 && c.origin != "" && w.Header().Get("Access-Control-Allow-Origin") != c.origin {
			t.Errorf("origin %q: ACAO %q", c.origin, w.Header().Get("Access-Control-Allow-Origin"))
		}
	}
	// "*" allows null.
	e.keys.add(testKey, KeyInfo{KeyID: 11, ProjectID: 1, KeyEnabled: true, ProjectEnabled: true, AllowedOrigins: []string{"*"}})
	h := authHdr()
	h["Origin"] = "null"
	if w := e.post("/api/1/envelope/", h, eventEnvelope()); w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("null with *: %d", w.Code)
	}
	// 401 responses carry CORS headers too.
	w = e.post("/api/1/envelope/", map[string]string{"Origin": "https://x.example"}, eventEnvelope())
	if w.Code != 401 || w.Header().Get("Access-Control-Allow-Origin") != "https://x.example" {
		t.Fatalf("401 CORS: %d %v", w.Code, w.Header())
	}
}

func TestItemRoutingAndOutcomes(t *testing.T) {
	e := newEnv(t, func(_ *Deps, o *Options) { o.MaxCheckInSize = 50 })
	body := envelope(`{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc"}`,
		`{"type":"event"}`, `{"message":"first"}`,
		`{"type":"event"}`, `{"message":"second"}`,
		`{"type":"span","item_count":1,"content_type":"application/vnd.sentry.items.span.v2+json"}`, `{"version":2,"items":[]}`,
		`{"type":"check_in"}`, `{"check_in_id":"`+strings.Repeat("a", 32)+`","monitor_slug":"x","status":"ok","pad":"`+strings.Repeat("p", 60)+`"}`,
		`{"type":"check_in"}`, `not json`,
		`{"type":"session"}`, `[1,2]`,
		`{"type":"session"}`, ``,
		`{"type":"whatever_new"}`, `{}`,
		`{"type":"client_report"}`, `{"timestamp":1764400000,"discarded_events":[{"reason":"sample_rate","category":"error","quantity":3},{"reason":"x","category":"y","quantity":-1}]}`,
	)
	w := e.post("/api/1/envelope/", authHdr(), body)
	if w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	ob := e.outcomes.last()
	want := []struct {
		typ    string
		kind   OutcomeKind
		reason string
		cat    Category
	}{
		{"event", OutcomeKept, "", CategoryError},
		{"event", OutcomeInvalid, InvalidDuplicateEvent, CategoryError},
		{"span", OutcomeDropped, "", CategorySpan},
		{"check_in", OutcomeTooLarge, "", CategoryMonitor},
		{"check_in", OutcomeInvalid, InvalidJSON, CategoryMonitor},
		{"session", OutcomeInvalid, InvalidNotObject, CategorySession},
		{"session", OutcomeInvalid, InvalidEmpty, CategorySession},
		{"whatever_new", OutcomeDropped, "", CategoryDefault},
		{"client_report", OutcomeKept, "", CategoryInternal},
	}
	if ob == nil || len(ob.Outcomes) != len(want) || ob.Status != 200 || ob.KeyID != 11 || ob.ProjectID != 1 {
		t.Fatalf("outcomes %+v", ob)
	}
	for i, wo := range want {
		o := ob.Outcomes[i]
		if o.ItemIndex != i || o.ItemType != wo.typ || o.Kind != wo.kind || o.Reason != wo.reason || o.Category != wo.cat {
			t.Errorf("item %d: %+v, want %+v", i, o, wo)
		}
	}
	units := e.queue.last()
	if len(units) != 2 {
		t.Fatalf("%d units", len(units))
	}
	cr := units[1].Records()[0]
	d, _ := cr["discarded"].([]map[string]any)
	if len(d) != 1 || d[0]["quantity"] != int64(3) || d[0]["reason"] != "sample_rate" {
		t.Fatalf("client report %v", cr)
	}
	if ev := units[0].Records()[0]; ev["message"] != "first" || ev["level"] != "info" && ev["level"] != "error" {
		t.Fatalf("event %v", ev)
	}
}

func TestJSONDepthLimit(t *testing.T) {
	e := newEnv(t)
	deep := `{"extra":` + strings.Repeat(`[`, 70) + strings.Repeat(`]`, 70) + `}`
	e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, deep))
	if o := e.outcomes.last().Outcomes[0]; o.Kind != OutcomeInvalid || o.Reason != InvalidTooDeep {
		t.Fatalf("outcome %+v", o)
	}
}

func TestTooManyItems(t *testing.T) {
	e := newEnv(t, func(_ *Deps, o *Options) { o.MaxItems = 3 })
	var items []string
	for i := 0; i < 4; i++ {
		items = append(items, `{"type":"log"}`, `{}`)
	}
	w := e.post("/api/1/envelope/", authHdr(), envelope(`{}`, items...))
	if w.Code != 413 || w.Header().Get("X-Sentry-Error") != "too many items" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("X-Sentry-Error"))
	}
}

func TestEventTooLarge(t *testing.T) {
	e := newEnv(t, func(_ *Deps, o *Options) { o.MaxEventSize = 100 })
	w := e.post("/api/1/envelope/", authHdr(), envelope(`{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc"}`, `{"type":"event"}`, `{"message":"`+strings.Repeat("x", 200)+`"}`))
	if w.Code != 200 || e.outcomes.last().Outcomes[0].Kind != OutcomeTooLarge {
		t.Fatalf("%d %+v", w.Code, e.outcomes.last())
	}
	if decodeBody(t, w)["id"] != "9ec79c33ec9942ab8353589fcb2e04dc" {
		t.Fatal("id not echoed")
	}
}

// --- filters and scrubbing hooks ---

type recFilter struct{ seenScrubbed bool }

func (f *recFilter) FilterEvent(_ context.Context, in FilterInput) (string, bool) {
	if u := getMap(in.Event, "user"); u != nil && u["email"] == "[Filtered]" {
		f.seenScrubbed = true
	}
	if m, _ := getString(getMap(in.Event, "logentry"), "formatted"); m == "drop me" {
		return "error_messages", true
	}
	return "", false
}

type recScrubber struct {
	mu     sync.Mutex
	types  []ItemType
	ipSeen string
}

func (s *recScrubber) Scrub(_ context.Context, in ScrubInput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.types = append(s.types, in.Type)
	if u := getMap(in.Payload, "user"); u != nil {
		s.ipSeen, _ = getString(u, "ip_address")
		if _, ok := u["email"]; ok {
			u["email"] = "[Filtered]"
		}
	}
}

func TestFilterAndScrubHooks(t *testing.T) {
	f, s := &recFilter{}, &recScrubber{}
	e := newEnv(t, func(d *Deps, _ *Options) { d.Filter, d.Scrubber = f, s })
	e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `{"message":"drop me"}`))
	if o := e.outcomes.last().Outcomes[0]; o.Kind != OutcomeFiltered || o.Reason != "error_messages" {
		t.Fatalf("outcome %+v", o)
	}
	if len(s.types) != 0 {
		t.Fatal("filtered event reached the scrubber")
	}
	e.post("/api/1/envelope/", authHdr(), envelope(`{}`,
		`{"type":"event"}`, `{"message":"keep","user":{"email":"jane@example.com","ip_address":"{{auto}}"}}`,
		`{"type":"client_report"}`, `{"discarded_events":[]}`))
	if f.seenScrubbed {
		t.Fatal("filter saw scrubbed data")
	}
	if len(s.types) != 1 || s.types[0] != ItemEvent {
		t.Fatalf("scrubbed types %v (client reports are never scrubbed)", s.types)
	}
	if s.ipSeen != "198.51.100.9" {
		t.Fatalf("scrubber saw ip %q: IP inference must run first", s.ipSeen)
	}
	rec := e.queue.last()[0].Records()[0]
	if rec["user.email"] != "[Filtered]" {
		t.Fatalf("record not extracted after scrubbing: %v", rec["user.email"])
	}
	if tags := rec["tags"].(map[string]string); tags["user"] != "email:[Filtered]" {
		t.Fatalf("derived user tag %q", tags["user"])
	}
}

// --- IP inference (7.5) ---

func TestIPInference(t *testing.T) {
	tests := []struct {
		name, payload, want string
	}{
		{"auto infers", `{"sdk":{"settings":{"infer_ip":"auto"}}}`, "198.51.100.9"},
		{"auto with {{auto}}", `{"sdk":{"settings":{"infer_ip":"auto"}},"user":{"ip_address":"{{auto}}"}}`, "198.51.100.9"},
		{"auto keeps literal", `{"sdk":{"settings":{"infer_ip":"auto"}},"user":{"ip_address":"203.0.113.7"}}`, "203.0.113.7"},
		{"never removes {{auto}}", `{"sdk":{"settings":{"infer_ip":"never"}},"user":{"ip_address":"{{auto}}"}}`, ""},
		{"never keeps literal", `{"sdk":{"settings":{"infer_ip":"never"}},"user":{"ip_address":"203.0.113.7"}}`, "203.0.113.7"},
		{"absent with {{auto}}", `{"user":{"ip_address":"{{auto}}"}}`, "198.51.100.9"},
		{"absent and missing: not inferred", `{"user":{"id":"u1"}}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, tc.payload))
			rec := e.queue.last()[0].Records()[0]
			got, _ := rec["user.ip_address"].(string)
			if got != tc.want {
				t.Fatalf("ip %q, want %q", got, tc.want)
			}
		})
	}
	// Session attrs and trusted proxies.
	e := newEnv(t, func(_ *Deps, o *Options) {
		o.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("10.0.0.0/8")}
	})
	r := httptest.NewRequest(http.MethodPost, "/api/1/envelope/", strings.NewReader(string(envelope(`{}`, `{"type":"session"}`,
		`{"sid":"`+strings.Repeat("b", 32)+`","started":"2026-11-29T07:20:00Z","status":"ok","attrs":{"release":"r@1","ip_address":"{{auto}}"}}`))))
	r.Header.Set("X-Sentry-Auth", authHdr()["X-Sentry-Auth"])
	r.Header.Set("X-Forwarded-For", "203.0.113.50, 10.1.2.3")
	r.RemoteAddr = "198.51.100.7:5555"
	e.do(r)
	if got := e.queue.last()[0].Records()[0]["ip_address"]; got != "203.0.113.50" {
		t.Fatalf("session ip %v", got)
	}
}

// --- timestamps and drift (7.4) ---

func TestClockDrift(t *testing.T) {
	e := newEnv(t)
	// Client clock 2 h behind: sent_at and timestamp both 2 h early → shifted by +2 h.
	sent := testNow.Add(-2 * time.Hour)
	evTS := sent.Add(-time.Second)
	body := envelope(`{"sent_at":"`+sent.Format(time.RFC3339Nano)+`"}`, `{"type":"event"}`,
		`{"timestamp":`+jsonNum(float64(evTS.UnixMicro())/1e6)+`}`)
	e.post("/api/1/envelope/", authHdr(), body)
	rec := e.queue.last()[0].Records()[0]
	if got := rec["timestamp"].(time.Time); !got.Equal(testNow.Add(-time.Second)) {
		t.Fatalf("drift-corrected timestamp %v, want %v", got, testNow.Add(-time.Second))
	}
	// Small drift (10 min) is not corrected.
	sent = testNow.Add(-10 * time.Minute)
	body = envelope(`{"sent_at":"`+sent.Format(time.RFC3339)+`"}`, `{"type":"event"}`, `{"timestamp":"`+sent.Format(time.RFC3339)+`"}`)
	e.post("/api/1/envelope/", authHdr(), body)
	if got := e.queue.last()[0].Records()[0]["timestamp"].(time.Time); !got.Equal(sent) {
		t.Fatalf("timestamp %v, want %v", got, sent)
	}
	// Far future / far past → received, original kept under _meta.
	for _, ts := range []string{"2027-06-01T00:00:00Z", "2026-01-01T00:00:00+00:00"} {
		e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `{"timestamp":"`+ts+`"}`))
		u := e.queue.last()[0].(*EventItem)
		if !u.Record.Timestamp.Equal(testNow) || !strings.Contains(string(u.Payload), `"_meta"`) {
			t.Fatalf("%s: timestamp %v payload meta missing", ts, u.Record.Timestamp)
		}
	}
	// Missing timestamp → received.
	e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `{}`))
	if got := e.queue.last()[0].Records()[0]["timestamp"].(time.Time); !got.Equal(testNow) {
		t.Fatalf("missing timestamp → %v", got)
	}
	// Session older than 5 days → invalid.
	e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"session"}`,
		`{"sid":"`+strings.Repeat("c", 32)+`","started":"2026-11-20T00:00:00Z","attrs":{"release":"r@1"}}`))
	if o := e.outcomes.last().Outcomes[0]; o.Kind != OutcomeInvalid || o.Reason != InvalidTimestamp {
		t.Fatalf("old session %+v", o)
	}
}

func jsonNum(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

// --- in-flight cap and back-pressure ---

type blockingQueue struct {
	enter   chan struct{}
	release chan struct{}
}

func (q *blockingQueue) TryEnqueue([]WorkUnit) bool {
	q.enter <- struct{}{}
	<-q.release
	return true
}

func TestInFlightCap(t *testing.T) {
	bq := &blockingQueue{enter: make(chan struct{}), release: make(chan struct{})}
	e := newEnv(t, func(d *Deps, o *Options) { d.Queue = bq; o.MaxInFlight = 1 })
	done := make(chan int)
	go func() { done <- e.post("/api/1/envelope/", authHdr(), eventEnvelope()).Code }()
	<-bq.enter
	w := e.post("/api/1/envelope/", authHdr(), eventEnvelope())
	if w.Code != 429 || w.Header().Get("Retry-After") != "5" || w.Header().Get("X-Sentry-Rate-Limits") != "5::organization:backpressure" {
		t.Fatalf("in-flight: %d %v", w.Code, w.Header())
	}
	close(bq.release)
	if c := <-done; c != 200 {
		t.Fatalf("first request %d", c)
	}
}

// scriptQuotas is a Quotas fake with fixed answers per category.
type scriptQuotas struct {
	mu       sync.Mutex
	active   []RateLimit
	limited  map[Category]*RateLimit
	sampled  map[Category]bool
	consumed []QuotaItem
	refunded []QuotaItem
}

func (q *scriptQuotas) Active(QuotaSubject, time.Time) []RateLimit { return q.active }
func (q *scriptQuotas) Consume(_ QuotaSubject, items []QuotaItem, _ time.Time) []QuotaDecision {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]QuotaDecision, len(items))
	for i, it := range items {
		switch {
		case q.limited[it.Category] != nil:
			out[i] = QuotaDecision{Limit: q.limited[it.Category]}
		case q.sampled[it.Category]:
			out[i] = QuotaDecision{Sampled: true}
		default:
			out[i] = QuotaDecision{Allowed: true}
			q.consumed = append(q.consumed, it)
		}
	}
	return out
}
func (q *scriptQuotas) Refund(_ QuotaSubject, items []QuotaItem, _ time.Time) {
	q.mu.Lock()
	q.refunded = append(q.refunded, items...)
	q.mu.Unlock()
}

func TestRateLimitResponses(t *testing.T) {
	errLimit := &RateLimit{Categories: []Category{CategoryError}, Scope: ScopeProject, Reason: ReasonProjectQuota, Until: testNow.Add(3600 * time.Second)}
	monLimit := &RateLimit{Categories: []Category{CategoryMonitor}, Scope: ScopeKey, Reason: ReasonKeyQuota, Until: testNow.Add(59500 * time.Millisecond)}
	checkIn := `{"check_in_id":"` + strings.Repeat("d", 32) + `","monitor_slug":"Nightly Job","status":"ok"}`

	t.Run("all handled items limited → 429", func(t *testing.T) {
		q := &scriptQuotas{limited: map[Category]*RateLimit{CategoryError: errLimit, CategoryMonitor: monLimit}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		w := e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `{}`, `{"type":"check_in"}`, checkIn, `{"type":"span"}`, `{}`))
		if w.Code != 429 || w.Header().Get("Retry-After") != "3600" {
			t.Fatalf("%d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
		}
		if got := w.Header().Get("X-Sentry-Rate-Limits"); got != "3600:error:project:project_quota, 60:monitor:key:key_quota" {
			t.Fatalf("X-Sentry-Rate-Limits %q", got)
		}
		if e.queue.last() != nil {
			t.Fatal("enqueued")
		}
		ob := e.outcomes.last()
		if ob.Status != 429 || ob.Outcomes[0].Kind != OutcomeRateLimited || ob.Outcomes[0].Reason != ReasonProjectQuota || ob.Outcomes[2].Kind != OutcomeDropped {
			t.Fatalf("outcomes %+v", ob)
		}
		if decodeBody(t, w)["detail"] != "rate limited" {
			t.Fatal("detail")
		}
	})
	t.Run("partly limited → 200 with header", func(t *testing.T) {
		q := &scriptQuotas{limited: map[Category]*RateLimit{CategoryMonitor: monLimit}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		w := e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `{}`, `{"type":"check_in"}`, checkIn))
		if w.Code != 200 || w.Header().Get("X-Sentry-Rate-Limits") != "60:monitor:key:key_quota" {
			t.Fatalf("%d %q", w.Code, w.Header().Get("X-Sentry-Rate-Limits"))
		}
		if len(e.queue.last()) != 1 {
			t.Fatal("event not enqueued")
		}
	})
	t.Run("sampled → 200, no header", func(t *testing.T) {
		q := &scriptQuotas{sampled: map[Category]bool{CategoryError: true}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		w := e.post("/api/1/envelope/", authHdr(), eventEnvelope())
		if w.Code != 200 || w.Header().Get("X-Sentry-Rate-Limits") != "" || e.outcomes.last().Outcomes[0].Kind != OutcomeSampled {
			t.Fatalf("%d %v", w.Code, e.outcomes.last())
		}
	})
	t.Run("only dropped types never 429", func(t *testing.T) {
		q := &scriptQuotas{limited: map[Category]*RateLimit{CategoryError: errLimit}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		if w := e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"span"}`, `{}`)); w.Code != 200 {
			t.Fatalf("%d", w.Code)
		}
	})
	t.Run("active category limit drops before parsing, invalid items consume nothing", func(t *testing.T) {
		q := &scriptQuotas{active: []RateLimit{*errLimit}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		w := e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"event"}`, `garbage`, `{"type":"check_in"}`, `bad`))
		if w.Code != 200 || w.Header().Get("X-Sentry-Rate-Limits") != "3600:error:project:project_quota" {
			t.Fatalf("%d %q", w.Code, w.Header().Get("X-Sentry-Rate-Limits"))
		}
		if ob := e.outcomes.last(); ob.Outcomes[0].Kind != OutcomeRateLimited || ob.Outcomes[1].Kind != OutcomeInvalid {
			t.Fatalf("%+v", ob.Outcomes)
		}
		if len(q.consumed) != 0 {
			t.Fatalf("consumed %v", q.consumed)
		}
	})
	t.Run("all-category limit answered before the body", func(t *testing.T) {
		all := RateLimit{Scope: ScopeOrganization, Reason: ReasonBackpressure, Until: testNow.Add(5 * time.Second)}
		q := &scriptQuotas{active: []RateLimit{all}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		w := e.post("/api/1/envelope/", authHdr(), []byte("not even an envelope"))
		if w.Code != 429 || w.Header().Get("X-Sentry-Rate-Limits") != "5::organization:backpressure" || e.outcomes.last() != nil {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
	})
	t.Run("client reports are never limited", func(t *testing.T) {
		q := &scriptQuotas{active: []RateLimit{*errLimit, {Categories: []Category{CategoryInternal}, Scope: ScopeKey, Until: testNow.Add(time.Hour)}}}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		w := e.post("/api/1/envelope/", authHdr(), envelope(`{}`, `{"type":"client_report"}`, `{"discarded_events":[]}`))
		if w.Code != 200 || e.outcomes.last().Outcomes[0].Kind != OutcomeKept {
			t.Fatalf("%d %+v", w.Code, e.outcomes.last())
		}
	})
	t.Run("queue full → 429 backpressure, quota refunded, all or nothing", func(t *testing.T) {
		q := &scriptQuotas{}
		e := newEnv(t, func(d *Deps, _ *Options) { d.Quotas = q })
		e.queue.full = true
		w := e.post("/api/1/envelope/", authHdr(), envelope(`{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc"}`, `{"type":"event"}`, `{}`, `{"type":"check_in"}`, checkIn))
		if w.Code != 429 || w.Header().Get("Retry-After") != "5" || w.Header().Get("X-Sentry-Rate-Limits") != "5::organization:backpressure" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
		if decodeBody(t, w)["detail"] != "server busy" {
			t.Fatal("detail")
		}
		if len(q.refunded) != 2 || q.refunded[1].MonitorSlug != "nightly-job" {
			t.Fatalf("refunded %+v", q.refunded)
		}
		for _, o := range e.outcomes.last().Outcomes {
			if o.Kind != OutcomeRateLimited || o.Reason != ReasonBackpressure {
				t.Fatalf("outcome %+v", o)
			}
		}
	})
}

func TestDailyCapDefault(t *testing.T) {
	var gotCap int64 = -1
	q := &capQuotas{seen: &gotCap}
	e := newEnv(t, func(d *Deps, o *Options) { d.Quotas = q; o.DefaultDailyCap = 500 })
	e.post("/api/1/envelope/", authHdr(), eventEnvelope())
	if gotCap != 500 {
		t.Fatalf("cap %d, want the telltale.yml default", gotCap)
	}
	zero := int64(0)
	e.keys.add(testKey, KeyInfo{KeyID: 11, ProjectID: 1, KeyEnabled: true, ProjectEnabled: true, DailyCap: &zero})
	e.post("/api/1/envelope/", authHdr(), eventEnvelope())
	if gotCap != 0 {
		t.Fatalf("cap %d, want the project's 0 (no cap)", gotCap)
	}
}

type capQuotas struct {
	unlimited
	seen *int64
}

func (q *capQuotas) Consume(s QuotaSubject, items []QuotaItem, now time.Time) []QuotaDecision {
	*q.seen = s.DailyCap
	return q.unlimited.Consume(s, items, now)
}

func TestFormatRateLimits(t *testing.T) {
	now := testNow
	got := formatRateLimits([]RateLimit{
		{Categories: []Category{CategoryError, CategoryMonitor}, Scope: ScopeKey, Reason: ReasonKeyQuota, Until: now.Add(1500 * time.Millisecond)},
		{Scope: ScopeOrganization, Until: now.Add(-time.Second)},
	}, now)
	if got != "2:error;monitor:key:key_quota, 1::organization" {
		t.Fatalf("%q", got)
	}
}

func TestPanicIs500(t *testing.T) {
	e := newEnv(t, func(d *Deps, _ *Options) { d.Filter = panicFilter{} })
	w := e.post("/api/1/envelope/", authHdr(), eventEnvelope())
	if w.Code != 500 || w.Header().Get("X-Sentry-Error") != "internal error" {
		t.Fatalf("%d", w.Code)
	}
}

type panicFilter struct{}

func (panicFilter) FilterEvent(context.Context, FilterInput) (string, bool) { panic("boom") }
