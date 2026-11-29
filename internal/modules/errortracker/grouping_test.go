package errortracker_test

import (
	"encoding/json"
	"strings"
	"testing"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/ingest"
)

func boolp(b bool) *bool { return &b }

type frame struct {
	Filename    string `json:"filename,omitempty"`
	AbsPath     string `json:"abs_path,omitempty"`
	Module      string `json:"module,omitempty"`
	Function    string `json:"function,omitempty"`
	Lineno      int    `json:"lineno,omitempty"`
	ContextLine string `json:"context_line,omitempty"`
	InApp       *bool  `json:"in_app,omitempty"`
}

// excEvent builds a record + payload pair for one exception with the given frames.
func excEvent(typ, value string, frames ...frame) (*ingest.EventRecord, []byte) {
	exc := map[string]any{"type": typ, "value": value, "stacktrace": map[string]any{"frames": frames}}
	payload, _ := json.Marshal(map[string]any{"exception": map[string]any{"values": []any{exc}}})
	rec := &ingest.EventRecord{Level: "error", Platform: "python", Exception: &ingest.ExceptionInfo{Type: typ, Value: value}}
	if n := len(frames); n > 0 {
		f := frames[n-1]
		rec.Frame = &ingest.FrameInfo{Filename: f.Filename, Module: f.Module, Function: f.Function, InApp: f.InApp}
	}
	return rec, payload
}

func msgEvent(msg string) (*ingest.EventRecord, []byte) {
	payload, _ := json.Marshal(map[string]any{"logentry": map[string]any{"formatted": msg}})
	return &ingest.EventRecord{Level: "info", Platform: "python", Message: msg}, payload
}

func group(rec *ingest.EventRecord, payload []byte) et.Grouping { return et.Group(rec, payload) }

func TestGroupingRules(t *testing.T) {
	app := func(fn string, line int) frame {
		return frame{Filename: "shop/cart.py", Module: "shop.cart", Function: fn, Lineno: line}
	}
	lib := frame{Filename: "requests/api.py", AbsPath: "/usr/lib/python3.13/site-packages/requests/api.py", Module: "requests.api", Function: "get", Lineno: 9}

	base := group(excEvent("KeyError", "'sku-1'", lib, app("add", 10), app("load", 20)))

	cases := []struct {
		name string
		g    et.Grouping
		same bool
	}{
		{"line numbers ignored", group(excEvent("KeyError", "'sku-1'", lib, app("add", 99), app("load", 7))), true},
		{"exception value ignored when there is a stack", group(excEvent("KeyError", "'sku-2'", lib, app("add", 10), app("load", 20))), true},
		{"library frames ignored (heuristic: site-packages)", group(excEvent("KeyError", "'sku-1'", app("add", 10), app("load", 20))), true},
		{"other function", group(excEvent("KeyError", "'sku-1'", lib, app("add", 10), app("save", 20))), false},
		{"other type", group(excEvent("IndexError", "'sku-1'", lib, app("add", 10), app("load", 20))), false},
	}
	for _, c := range cases {
		if got := c.g.Hash == base.Hash; got != c.same {
			t.Errorf("%s: same hash = %v, want %v (%v vs %v)", c.name, got, c.same, c.g.Components, base.Components)
		}
	}
	if base.Type != "error" || base.Title != "KeyError: 'sku-1'" || base.Culprit != "shop.cart in load" {
		t.Errorf("describe: %q %q %q", base.Type, base.Title, base.Culprit)
	}
}

func TestGroupingAllFramesWhenNoneInApp(t *testing.T) {
	f1 := frame{Filename: "node:internal/a", Function: "x", InApp: boolp(false)}
	f2 := frame{Filename: "node:internal/b", Function: "y", InApp: boolp(false)}
	g1 := group(excEvent("Error", "boom", f1, f2))
	g2 := group(excEvent("Error", "boom", f1))
	if g1.Hash == g2.Hash {
		t.Error("with no in-app frame all frames must count")
	}
	if !strings.Contains(strings.Join(g1.Components, " "), "fn:y") {
		t.Errorf("components %v", g1.Components)
	}
	// One in-app frame anywhere: only in-app frames count.
	app := frame{Filename: "/srv/app.js", Function: "main", InApp: boolp(true)}
	if group(excEvent("Error", "boom", f1, app)).Hash != group(excEvent("Error", "boom", f2, app)).Hash {
		t.Error("non-app frames must not count when an in-app frame exists")
	}
}

func TestGroupingJSURLAndAnonymousFunctions(t *testing.T) {
	a := frame{Filename: "http://127.0.0.1:61388/static/app.3f9a2b1c4d.js?v=1", Function: "?", ContextLine: "pay()", InApp: boolp(true)}
	b := frame{Filename: "https://shop.example.com/static/app.77aa88bb99.js", Function: "?", ContextLine: "pay()", InApp: boolp(true)}
	ga, gb := group(excEvent("TypeError", "x is undefined", a)), group(excEvent("TypeError", "x is undefined", b))
	if ga.Hash != gb.Hash {
		t.Errorf("host, port, query and bundle hash must not split issues: %v vs %v", ga.Components, gb.Components)
	}
	if want := "frame:f:/static/app.<hash>.js|ctx:pay()"; ga.Components[1] != want {
		t.Errorf("component = %q, want %q", ga.Components[1], want)
	}
}

func TestGroupingNoStackUsesParameterisedValue(t *testing.T) {
	g1 := group(excEvent("ValueError", "order 1234 failed"))
	g2 := group(excEvent("ValueError", "order 98 failed"))
	g3 := group(excEvent("ValueError", "payment failed"))
	if g1.Hash != g2.Hash || g1.Hash == g3.Hash {
		t.Errorf("value grouping: %v %v %v", g1.Components, g2.Components, g3.Components)
	}
}

func TestGroupingMessages(t *testing.T) {
	a, b := group(msgEvent("user 42 logged in from 10.0.0.1")), group(msgEvent("user 7 logged in from 192.168.1.9"))
	if a.Hash != b.Hash {
		t.Errorf("parameterised messages: %v vs %v", a.Components, b.Components)
	}
	if a.Type != "default" || a.Title != "user 42 logged in from 10.0.0.1" {
		t.Errorf("describe: %q %q", a.Type, a.Title)
	}
	// The template wins over the formatted message.
	payload, _ := json.Marshal(map[string]any{"logentry": map[string]any{"message": "job %s failed", "formatted": "job nightly failed"}})
	tmpl := group(&ingest.EventRecord{Message: "job nightly failed"}, payload)
	payload2, _ := json.Marshal(map[string]any{"logentry": map[string]any{"message": "job %s failed", "formatted": "job hourly failed"}})
	if tmpl.Hash != group(&ingest.EventRecord{Message: "job hourly failed"}, payload2).Hash {
		t.Error("logentry template must group across params")
	}
	if tmpl.Title != "job nightly failed" {
		t.Errorf("title %q", tmpl.Title)
	}
}

func TestGroupingSyntheticExceptionGroupsByMessage(t *testing.T) {
	rec, _ := excEvent("", "disk full", frame{Filename: "/app/a.js", Function: "one", InApp: boolp(true)})
	rec.Message = "disk full"
	rec.Exception.MechanismSynthetic = boolp(true)
	payload, _ := json.Marshal(map[string]any{"logentry": map[string]any{"formatted": "disk full"}, "exception": map[string]any{"values": []any{
		map[string]any{"value": "disk full", "mechanism": map[string]any{"synthetic": true},
			"stacktrace": map[string]any{"frames": []any{map[string]any{"filename": "/app/a.js", "function": "one", "in_app": true}}}},
	}}})
	g := group(rec, payload)
	if g.Type != "default" || g.Title != "disk full" || g.Hash != group(msgEvent("disk full")).Hash {
		t.Errorf("synthetic: %q %q %v", g.Type, g.Title, g.Components)
	}
}

func TestGroupingThreadStack(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"threads": map[string]any{"values": []any{
		map[string]any{"current": false, "stacktrace": map[string]any{"frames": []any{map[string]any{"module": "w", "function": "idle"}}}},
		map[string]any{"crashed": true, "stacktrace": map[string]any{"frames": []any{map[string]any{"module": "w", "function": "crash"}}}},
	}}})
	g := group(&ingest.EventRecord{}, payload)
	if len(g.Components) != 1 || g.Components[0] != "frame:m:w|fn:crash" {
		t.Errorf("thread stack components %v", g.Components)
	}
}

func TestGroupingFingerprint(t *testing.T) {
	rec, payload := excEvent("KeyError", "x", frame{Module: "m", Function: "f"})
	def := group(rec, payload)

	rec.Fingerprint = []string{"{{ default }}"}
	if g := group(rec, payload); g.Hash == def.Hash || strings.Join(g.Components, ",") != strings.Join(def.Components, ",") {
		t.Errorf("{{ default }} expands to the default components, under its own kind: %v", g.Components)
	}
	rec.Fingerprint = []string{"{{default}}", "tenant-a"}
	withTenant := group(rec, payload)
	rec.Fingerprint = []string{"{{ default }}", "tenant-b"}
	if withTenant.Hash == group(rec, payload).Hash {
		t.Error("extra fingerprint entries must split")
	}
	rec.Fingerprint = []string{"db", "{{ transaction }}"}
	rec.Transaction = "/checkout"
	g1 := group(rec, payload)
	rec.Transaction = "/cart"
	if g1.Hash == group(rec, payload).Hash {
		t.Error("{{ transaction }} must expand")
	}
	// A literal fingerprint ignores the exception entirely.
	other, otherPayload := excEvent("IndexError", "y", frame{Module: "z", Function: "q"})
	other.Fingerprint = []string{"payment-gateway", "timeout"}
	rec.Fingerprint = []string{"payment-gateway", "timeout"}
	if group(rec, payload).Hash != group(other, otherPayload).Hash {
		t.Error("same literal fingerprint must group together")
	}
}

func TestTitleTruncatedAndFirstLine(t *testing.T) {
	g := group(excEvent("E", "line one\nline two "+strings.Repeat("x", 600)))
	if g.Title != "E: line one" {
		t.Errorf("title %q", g.Title)
	}
	g = group(excEvent("E", strings.Repeat("é", 700)))
	if n := len([]rune(g.Title)); n != 512 {
		t.Errorf("title runes = %d, want 512", n)
	}
	var md map[string]any
	if err := json.Unmarshal([]byte(g.Metadata), &md); err != nil || md["type"] != "E" {
		t.Errorf("metadata %s %v", g.Metadata, err)
	}
}

func TestParameterize(t *testing.T) {
	for in, want := range map[string]string{
		"order 1234 failed":                           "order <int> failed",
		"id 550e8400-e29b-41d4-a716-446655440000 bad": "id <uuid> bad",
		"at 2026-11-29T07:24:52.98Z ok":               "at <date> ok",
		"ptr 0xdeadbeef":                              "ptr <hex>",
		"trace 4bf92f3577b34da6 lost":                 "trace <hex> lost",
		"accepted deadbeef":                           "accepted deadbeef",
		"from 203.0.113.7":                            "from <ip>",
		"took 1.5s":                                   "took <int>s",
	} {
		if got := et.Parameterize(in); got != want {
			t.Errorf("Parameterize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBadPayloadFallsBackToRecord(t *testing.T) {
	rec := &ingest.EventRecord{Exception: &ingest.ExceptionInfo{Type: "E", Value: "v"},
		Frame: &ingest.FrameInfo{Module: "m", Function: "f"}}
	g := group(rec, []byte(`{"exception": "not an object"}`))
	if g.Type != "error" || len(g.Components) != 2 || g.Culprit != "m in f" {
		t.Errorf("fallback grouping %v %q", g.Components, g.Culprit)
	}
}

// ---------------------------------------------------------------------------------------------------------
// Real SDK fixtures
// ---------------------------------------------------------------------------------------------------------

func TestGroupingFixtures(t *testing.T) {
	cases := []struct {
		fixture, typ, title, culprit string
	}{
		{"python/exception", "error", "ValueError: card declined for amount 1999", "scenarios in charge_card"},
		{"node/exception", "error", "Error: card declined for amount 1999", "node-scenarios in chargeCard"},
		{"browser/exception", "error", "Error: card declined for amount 1999", "/app.js in chargeCard"},
		{"browser/exception_uncaught", "error", "Error: card declined for amount 1999", ""},
		{"browser/exception_minified", "error", "Error: card declined for amount 1999", ""},
		{"python/message", "default", "disk usage above threshold", ""},
		{"node/message", "default", "disk usage above threshold", ""},
		{"browser/message", "default", "disk usage above threshold", ""},
		{"python/custom_fingerprint", "error", "TimeoutError: gateway timed out", ""},
		{"node/custom_fingerprint", "error", "Error: gateway timed out", ""},
		{"browser/custom_fingerprint", "error", "Error: gateway timed out", ""},
	}
	hashes := map[string]et.Hash{}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			ev := fixtureEvents(t, c.fixture)[0]
			g := et.Group(&ev.Record, ev.Payload)
			if g.Type != c.typ || g.Title != c.title {
				t.Errorf("type/title = %q %q, want %q %q", g.Type, g.Title, c.typ, c.title)
			}
			if c.culprit != "" && g.Culprit != c.culprit {
				t.Errorf("culprit = %q, want %q", g.Culprit, c.culprit)
			}
			if g.Culprit == "" {
				t.Errorf("empty culprit")
			}
			hashes[c.fixture] = g.Hash
			t.Logf("components %v", g.Components)
		})
	}
	// Q21: a message groups by its text, whatever stack the SDK attached (Python threads, JS synthetic).
	if hashes["python/message"] != hashes["node/message"] || hashes["node/message"] != hashes["browser/message"] {
		t.Error("the same message must hash the same from every SDK")
	}
	// The same SDK fingerprint groups together across SDKs and exception types.
	if hashes["python/custom_fingerprint"] != hashes["node/custom_fingerprint"] ||
		hashes["node/custom_fingerprint"] != hashes["browser/custom_fingerprint"] {
		t.Error("the same fingerprint must hash the same")
	}
	if hashes["browser/exception"] == hashes["browser/message"] || hashes["python/exception"] == hashes["node/exception"] {
		t.Error("different errors must not share a hash")
	}
}

// TestGroupingStableAcrossRepeats: every event of a multi-event fixture keeps its hash when replayed.
func TestPrepareFixtures(t *testing.T) {
	for _, name := range []string{"python/exception", "node/exception", "browser/exception"} {
		ev := fixtureEvents(t, name)[0]
		p, err := et.Prepare(ev)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !p.HasUser || p.UserHash != et.UserHash("id:user-1001") {
			t.Errorf("%s: user hash not from id", name)
		}
		for _, tg := range p.Tags {
			if tg.Key == "user" {
				t.Errorf("%s: the user tag must never be stored", name)
			}
		}
		raw, err := et.DecodePayload(p.Payload)
		if err != nil || string(raw) != string(ev.Payload) || p.PayloadSize != len(ev.Payload) {
			t.Errorf("%s: payload round trip failed: %v", name, err)
		}
	}
}
