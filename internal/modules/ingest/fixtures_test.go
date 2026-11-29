package ingest

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Table tests built from the captured SDK fixtures (read-only). They replay each fixture through the
// handler with recording fakes, the way the conformance runner does, and check the spec's promises.

func fixtureNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, sdk := range []string{"python", "node", "browser"} {
		entries, err := os.ReadDir(filepath.Join(fixturesDir, sdk))
		if err != nil {
			t.Skipf("fixtures not available: %v", err)
		}
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), "_") {
				names = append(names, sdk+"/"+e.Name())
			}
		}
	}
	return names
}

func envForFixture(t *testing.T, reqs []fixtureRequest, origins []string) *env {
	e := newEnv(t)
	if origins == nil {
		origins = []string{"*"}
	}
	e.keys.add(fixtureKey(reqs), KeyInfo{KeyID: 21, ProjectID: 1, KeyEnabled: true, ProjectEnabled: true, AllowedOrigins: origins})
	return e
}

// TestFixturesAccepted: every captured request is accepted, nothing is invalid or too large, and every
// handled item is kept (the "never break an SDK" rule).
func TestFixturesAccepted(t *testing.T) {
	_, haveBr := lookupDecoder("br")
	for _, name := range fixtureNames(t) {
		t.Run(name, func(t *testing.T) {
			reqs := loadFixture(t, name)
			e := envForFixture(t, reqs, nil)
			// Fixtures were captured at their own time: run the clock at each request's sent_at.
			for _, fr := range reqs {
				e.outcomes.reset()
				w := e.replay(fr)
				if fr.Method == http.MethodOptions {
					if w.Code != http.StatusNoContent {
						t.Fatalf("%s: OPTIONS status %d", fr.File, w.Code)
					}
					continue
				}
				if name == "python/compression_br" && !haveBr {
					if w.Code != http.StatusUnsupportedMediaType {
						t.Fatalf("%s: br without decoder: status %d, want 415", fr.File, w.Code)
					}
					continue
				}
				if w.Code != http.StatusOK {
					t.Fatalf("%s: status %d body %s", fr.File, w.Code, w.Body.String())
				}
				ob := e.outcomes.last()
				if ob == nil {
					t.Fatalf("%s: no outcomes recorded", fr.File)
				}
				if len(ob.Outcomes) == 0 {
					t.Fatalf("%s: no items", fr.File)
				}
				for _, o := range ob.Outcomes {
					want := OutcomeDropped
					if isHandled(o.ItemType) {
						want = OutcomeKept
					}
					if o.Kind != want {
						t.Errorf("%s: item %d (%s) outcome %s/%s, want %s", fr.File, o.ItemIndex, o.ItemType, o.Kind, o.Reason, want)
					}
				}
				if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "x-sentry-rate-limits") {
					t.Errorf("%s: expose headers missing", fr.File)
				}
			}
		})
	}
}

// --- record checks, following the worked examples of EXPECT_FORMAT.md section 4 ---

func checkRecord(t *testing.T, label string, got map[string]any, want map[string]any) {
	t.Helper()
	for k, wv := range want {
		gv, present := got[k]
		switch w := wv.(type) {
		case absentT:
			if present {
				t.Errorf("%s %s: want absent, got %v", label, k, gv)
			}
			continue
		case anyT:
			if !present {
				t.Errorf("%s %s: want present", label, k)
			}
			continue
		case *regexp.Regexp:
			s, _ := gv.(string)
			if !present || !w.MatchString(s) {
				t.Errorf("%s %s: want match %s, got %v", label, k, w, gv)
			}
			continue
		case map[string]string:
			tags, _ := gv.(map[string]string)
			for tk, tv := range w {
				if tags[tk] != tv {
					t.Errorf("%s tags[%s]: want %q, got %q", label, tk, tv, tags[tk])
				}
			}
			continue
		}
		if !present {
			t.Errorf("%s %s: want %v, absent", label, k, wv)
			continue
		}
		if !equalValue(gv, wv) {
			t.Errorf("%s %s: want %v (%T), got %v (%T)", label, k, wv, wv, gv, gv)
		}
	}
}

type absentT struct{}
type anyT struct{}

var (
	absent = absentT{}
	anyVal = anyT{}
)

func re(s string) *regexp.Regexp { return regexp.MustCompile("^(?:" + s + ")$") }

func equalValue(got, want any) bool {
	switch w := want.(type) {
	case int:
		switch g := got.(type) {
		case int64:
			return g == int64(w)
		case float64:
			return g == float64(w)
		}
		return false
	case float64:
		switch g := got.(type) {
		case int64:
			return float64(g) == w
		case float64:
			return g == w
		}
		return false
	case time.Time:
		g, ok := got.(time.Time)
		return ok && g.Equal(w)
	}
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	return string(a) == string(b)
}

func recordsOf(t *testing.T, units []WorkUnit, typ ItemType) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, u := range units {
		if u.Type() == typ {
			out = append(out, u.Records()...)
		}
	}
	return out
}

func TestFixturePythonException(t *testing.T) {
	reqs := loadFixture(t, "python/exception")
	e := envForFixture(t, reqs, nil)
	w := e.replay(reqs[0])
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var body map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["id"] != "8103f5cbbac6478484eac46e584d4fdc" || len(body) != 1 {
		t.Fatalf("body %s", w.Body.String())
	}
	if w.Header().Get("X-Sentry-Rate-Limits") != "" {
		t.Fatal("rate limit header on unlimited request")
	}
	ev := recordsOf(t, e.queue.last(), ItemEvent)
	if len(ev) != 1 {
		t.Fatalf("%d events", len(ev))
	}
	checkRecord(t, "event", ev[0], map[string]any{
		"event_id": "8103f5cbbac6478484eac46e584d4fdc", "level": "error", "platform": "python",
		"release": "py-app@1.0.0", "environment": "production", "server_name": "conformance-host",
		"handled": true, "exception.type": "ValueError", "exception.value": "card declined for amount 1999",
		"exception.mechanism.type": "generic", "exception.mechanism.handled": true, "exceptions_count": 1,
		"frames_count": 2, "frame.function": "charge_card", "frame.filename": "scenarios.py",
		"frame.abs_path": "/app/scenarios.py", "frame.module": "scenarios", "frame.lineno": 63,
		"frame.in_app": absent, "user.id": "user-1001", "user.email": "jane.doe@example.com",
		"user.ip_address": "203.0.113.7", "tags": map[string]string{"feature": "checkout", "region": "eu-test", "user": "id:user-1001", "handled": "yes"},
		"fingerprint": absent, "contexts.runtime.name": "CPython", "contexts.trace.trace_id": re("[0-9a-f]{32}"),
		"breadcrumbs_count": 3, "sdk.name": "sentry.python", "sdk.version": "3.0.1",
		"timestamp": time.Date(2026, 11, 29, 7, 24, 52, 987736000, time.UTC), "received": testNow,
	})
}

func TestFixtureBrowserException(t *testing.T) {
	reqs := loadFixture(t, "browser/exception")
	e := envForFixture(t, reqs, []string{"127.0.0.1"})
	var sessions, events []map[string]any
	for _, fr := range reqs {
		w := e.replay(fr)
		if w.Code != 200 {
			t.Fatalf("%s: status %d %s", fr.File, w.Code, w.Body.String())
		}
		if !re(`http://127\.0\.0\.1:\d+`).MatchString(w.Header().Get("Access-Control-Allow-Origin")) {
			t.Fatalf("%s: ACAO %q", fr.File, w.Header().Get("Access-Control-Allow-Origin"))
		}
		sessions = append(sessions, recordsOf(t, e.queue.last(), ItemSession)...)
		events = append(events, recordsOf(t, e.queue.last(), ItemEvent)...)
	}
	if len(events) != 1 || len(sessions) < 1 {
		t.Fatalf("events=%d sessions=%d", len(events), len(sessions))
	}
	checkRecord(t, "event", events[0], map[string]any{
		"level": "error", "platform": "javascript", "release": "web-app@1.0.0", "environment": "production",
		"handled": true, "exception.type": "Error", "exception.value": "card declined for amount 1999",
		"exception.mechanism.type": "generic", "frames_count": 4, "frame.function": "chargeCard",
		"frame.filename": re(`http://127\.0\.0\.1:\d+/app\.js`), "frame.lineno": 10783, "frame.colno": 9,
		"frame.in_app": true, "user.id": "user-1001", "user.ip_address": "203.0.113.7",
		"tags":              map[string]string{"feature": "checkout", "region": "eu-test"},
		"request.url":       re(`http://127\.0\.0\.1:\d+/index\.html\?scenario=exception&port=\d+`),
		"breadcrumbs_count": 2, "sdk.name": "sentry.javascript.browser", "sdk.version": "11.20.0",
		"debug_ids": absent,
	})
	checkRecord(t, "session", sessions[0], map[string]any{
		"sid": re("[0-9a-f]{32}"), "status": "ok", "release": "web-app@1.0.0", "environment": "production",
	})
}

func TestFixtureBrowserOriginRejected(t *testing.T) {
	reqs := loadFixture(t, "browser/exception")
	e := envForFixture(t, reqs, []string{"https://app.example.com"})
	w := e.replay(reqs[0])
	if w.Code != http.StatusForbidden || w.Header().Get("X-Sentry-Error") != "origin not allowed" {
		t.Fatalf("status %d, X-Sentry-Error %q", w.Code, w.Header().Get("X-Sentry-Error"))
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("ACAO set for a disallowed origin")
	}
	if e.queue.last() != nil {
		t.Fatal("enqueued despite 403")
	}
}

func TestFixturePythonCronCheckin(t *testing.T) {
	reqs := loadFixture(t, "python/cron_checkin")
	e := envForFixture(t, reqs, nil)
	var cis []map[string]any
	for _, fr := range reqs {
		if w := e.replay(fr); w.Code != 200 {
			t.Fatalf("%s: %d", fr.File, w.Code)
		}
		cis = append(cis, recordsOf(t, e.queue.last(), ItemCheckIn)...)
	}
	if len(cis) != 2 {
		t.Fatalf("%d check-ins", len(cis))
	}
	checkRecord(t, "in_progress", cis[0], map[string]any{
		"check_in_id": re("[0-9a-f]{32}"), "monitor_slug": "nightly-report", "status": "in_progress",
		"duration": absent, "release": "py-app@1.0.0", "environment": "production",
		"monitor_config.schedule.type": "crontab", "monitor_config.schedule.value": "0 2 * * *",
		"monitor_config.timezone": "UTC", "monitor_config.checkin_margin": 5, "monitor_config.max_runtime": 30,
		"monitor_config.failure_issue_threshold": 2, "monitor_config.recovery_threshold": 1,
		"trace_id": re("[0-9a-f]{32}"),
	})
	checkRecord(t, "ok", cis[1], map[string]any{
		"monitor_slug": "nightly-report", "status": "ok", "duration": 12.5, "monitor_config.schedule.type": absent,
	})
	if cis[0]["check_in_id"] != cis[1]["check_in_id"] {
		t.Fatal("check_in_id differs between in_progress and ok")
	}
}

func TestFixtureMessages(t *testing.T) {
	for _, name := range []string{"python/message", "node/message", "browser/message"} {
		t.Run(name, func(t *testing.T) {
			reqs := loadFixture(t, name)
			e := envForFixture(t, reqs, nil)
			var events []map[string]any
			for _, fr := range reqs {
				e.replay(fr)
				events = append(events, recordsOf(t, e.queue.last(), ItemEvent)...)
				e.queue.reset()
			}
			if len(events) != 1 {
				t.Fatalf("%d events", len(events))
			}
			checkRecord(t, "message", events[0], map[string]any{"level": "warning", "message": anyVal, "frame.function": anyVal})
			if strings.HasPrefix(name, "python") {
				checkRecord(t, "message", events[0], map[string]any{"exceptions_count": 0, "exception.type": absent})
			} else {
				checkRecord(t, "message", events[0], map[string]any{"exception.type": absent, "exception.mechanism.synthetic": true})
			}
		})
	}
}

func TestFixtureMinifiedDebugIDs(t *testing.T) {
	reqs := loadFixture(t, "browser/exception_minified")
	e := envForFixture(t, reqs, nil)
	var events []map[string]any
	for _, fr := range reqs {
		e.replay(fr)
		events = append(events, recordsOf(t, e.queue.last(), ItemEvent)...)
		e.queue.reset()
	}
	if len(events) != 1 {
		t.Fatalf("%d events", len(events))
	}
	ids, _ := events[0]["debug_ids"].([]map[string]any)
	if len(ids) == 0 {
		t.Fatal("no debug_ids")
	}
	if !re(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).MatchString(ids[0]["debug_id"].(string)) {
		t.Fatalf("debug_id %v", ids[0]["debug_id"])
	}
	if !strings.HasSuffix(ids[0]["code_file"].(string), "app.min.js") {
		t.Fatalf("code_file %v", ids[0]["code_file"])
	}
}

func TestFixtureAttachmentAndFingerprint(t *testing.T) {
	reqs := loadFixture(t, "node/attachment")
	e := envForFixture(t, reqs, nil)
	found := false
	for _, fr := range reqs {
		e.outcomes.reset()
		e.replay(fr)
		ob := e.outcomes.last()
		if ob != nil && len(ob.Outcomes) == 2 && ob.Outcomes[0].ItemType == "event" {
			found = true
			if ob.Outcomes[0].Kind != OutcomeKept || ob.Outcomes[1].Kind != OutcomeDropped || ob.Outcomes[1].ItemType != "attachment" {
				t.Fatalf("outcomes %+v", ob.Outcomes)
			}
		}
	}
	if !found {
		t.Fatal("no event+attachment envelope in node/attachment")
	}

	for _, name := range []string{"python/custom_fingerprint", "node/custom_fingerprint", "browser/custom_fingerprint"} {
		reqs := loadFixture(t, name)
		e := envForFixture(t, reqs, nil)
		var events []map[string]any
		for _, fr := range reqs {
			e.replay(fr)
			events = append(events, recordsOf(t, e.queue.last(), ItemEvent)...)
			e.queue.reset()
		}
		if len(events) != 1 {
			t.Fatalf("%s: %d events", name, len(events))
		}
		checkRecord(t, name, events[0], map[string]any{"fingerprint": []string{"payment-gateway", "timeout"}})
	}
}

func TestFixtureSessions(t *testing.T) {
	reqs := loadFixture(t, "python/sessions_crashed")
	e := envForFixture(t, reqs, nil)
	var sessions []map[string]any
	for _, fr := range reqs {
		e.replay(fr)
		sessions = append(sessions, recordsOf(t, e.queue.last(), ItemSession)...)
		e.queue.reset()
	}
	if len(sessions) == 0 {
		t.Fatal("no sessions")
	}
	last := sessions[len(sessions)-1]
	checkRecord(t, "session", last, map[string]any{"status": "crashed", "init": true, "sid": re("[0-9a-f]{32}"), "release": anyVal, "started": anyVal})
}

func TestFixturePreflight(t *testing.T) {
	reqs := loadFixture(t, "browser/cors_preflight")
	e := envForFixture(t, reqs, nil)
	w := e.replay(reqs[0])
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("status %d body %q", w.Code, w.Body.String())
	}
	h := w.Header()
	if !strings.Contains(h.Get("Access-Control-Allow-Headers"), "x-sentry-auth") ||
		h.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:61388" ||
		h.Get("Access-Control-Allow-Methods") != "POST, OPTIONS" || h.Get("Access-Control-Max-Age") != "3600" {
		t.Fatalf("preflight headers %v", h)
	}
}
