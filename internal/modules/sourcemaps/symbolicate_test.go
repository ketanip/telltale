package sourcemaps_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/sourcemaps"
)

// fixtureEvent is the event of conformance fixture browser/exception_minified (the third envelope line),
// with the record fields ingest extracts for it.
func fixtureEvent(t *testing.T, project int64, withDebugID bool) *ingest.EventItem {
	t.Helper()
	b := readFixture(t, "../exception_minified/body.bin")
	lines := bytes.Split(b, []byte("\n"))
	payload := lines[2]
	in := true
	line, col := int64(15), int64(32007)
	e := &ingest.EventItem{UnitMeta: ingest.UnitMeta{ProjectID: project}, Payload: append([]byte(nil), payload...),
		Record: ingest.EventRecord{EventID: "0d19a7c19aec48f6b9f9a64d9e02ec96", Platform: "javascript", Release: "web-app@1.0.0",
			Exception: &ingest.ExceptionInfo{Type: "Error", Value: "card declined for amount 1999"},
			Frame:     &ingest.FrameInfo{Filename: "http://127.0.0.1:61388/app.min.js", Function: "fc", Lineno: &line, Colno: &col, InApp: &in},
		}}
	if withDebugID {
		e.Record.DebugIDs = []ingest.DebugID{{CodeFile: "http://127.0.0.1:61388/app.min.js", DebugID: fixtureDebugID}}
	} else {
		var m map[string]any
		_ = json.Unmarshal(e.Payload, &m)
		delete(m, "debug_meta")
		e.Payload, _ = json.Marshal(m)
	}
	return e
}

func frames(t *testing.T, payload []byte, key string) []map[string]any {
	t.Helper()
	var m struct {
		Exception struct {
			Values []map[string]json.RawMessage `json:"values"`
		} `json:"exception"`
	}
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatal(err)
	}
	var st struct {
		Frames []map[string]any `json:"frames"`
	}
	_ = json.Unmarshal(m.Exception.Values[0][key], &st)
	return st.Frames
}

func errorsOf(t *testing.T, payload []byte) []map[string]any {
	var m struct {
		Errors []map[string]any `json:"errors"`
	}
	_ = json.Unmarshal(payload, &m)
	return m.Errors
}

func checkSymbolicated(t *testing.T, e *ingest.EventItem, via string) {
	t.Helper()
	fs := frames(t, e.Payload, "stacktrace")
	if len(fs) != 2 {
		t.Fatalf("frames %v", fs)
	}
	top := fs[1]
	want := map[string]any{"abs_path": "http://127.0.0.1:61388/browser/app-min.js", "filename": "/browser/app-min.js",
		"lineno": float64(15), "function": "chargeCard", "in_app": true,
		"context_line": "  throw new Error(`card declined for amount ${amount}`);"}
	for k, v := range want {
		if top[k] != v {
			t.Errorf("top frame %s = %v, want %v", k, top[k], v)
		}
	}
	if pre, _ := top["pre_context"].([]any); len(pre) != 5 || pre[4] != "function chargeCard(amount) {" {
		t.Errorf("pre_context %v", top["pre_context"])
	}
	if post, _ := top["post_context"].([]any); len(post) == 0 || post[0] != "}" {
		t.Errorf("post_context %v", top["post_context"])
	}
	data, _ := top["data"].(map[string]any)
	if data["resolved_with"] != via || data["symbolicated"] != true {
		t.Errorf("data %v", data)
	}
	if fs[0]["lineno"] != float64(18) || fs[0]["function"] != "?" {
		t.Errorf("caller frame %v", fs[0])
	}
	raw := frames(t, e.Payload, "raw_stacktrace")
	if len(raw) != 2 || raw[1]["function"] != "fc" || raw[1]["colno"] != float64(32007) {
		t.Errorf("raw_stacktrace %v", raw)
	}
	if f := e.Record.Frame; f == nil || f.Function != "chargeCard" || f.Filename != "/browser/app-min.js" || *f.Lineno != 15 {
		t.Errorf("record frame %+v", f)
	}
	if errs := errorsOf(t, e.Payload); len(errs) != 0 {
		t.Errorf("processing errors %v", errs)
	}
}

func TestSymbolicateByDebugID(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	e := fixtureEvent(t, 1, true)
	before := string(e.Payload)
	if en.svc.Symbolicate(bg(), e) {
		t.Fatal("nothing uploaded: must not change")
	}
	if string(e.Payload) != before {
		t.Fatal("payload changed without maps")
	}
	en.storeBundle(t, fixtureBundle(t), "", "web-app")
	if !en.svc.Symbolicate(bg(), e) {
		t.Fatal("not symbolicated")
	}
	checkSymbolicated(t, e, "debug-id")

	// Idempotent: a second run (an SDK resend of the stored payload) changes nothing.
	if en.svc.Symbolicate(bg(), e) {
		t.Error("second run changed frames again")
	}

	// Other projects do not see the bundle.
	other := fixtureEvent(t, 2, true)
	if en.svc.Symbolicate(bg(), other) {
		t.Error("project 2 used project 1's bundle")
	}
}

func TestSymbolicateByRelease(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	// Release bundle without debug IDs: the minified file's sourceMappingURL comment leads to the map.
	en.storeBundle(t, buildBundle(t, "",
		bundleEntry{"files/_/_/app.min.js", "~/app.min.js", "minified_source", nil, readFixture(t, "app.min.js")},
		bundleEntry{"files/_/_/app.min.js.map", "~/app.min.js.map", "source_map", nil, readFixture(t, "app.min.js.map")},
	), "web-app@1.0.0", "web-app")
	e := fixtureEvent(t, 1, false)
	if !en.svc.Symbolicate(bg(), e) {
		t.Fatalf("not symbolicated: %s", e.Payload)
	}
	checkSymbolicated(t, e, "release")

	// Another release finds nothing and adds no error.
	e2 := fixtureEvent(t, 1, false)
	e2.Record.Release = "web-app@2.0.0"
	if en.svc.Symbolicate(bg(), e2) || len(errorsOf(t, e2.Payload)) != 0 {
		t.Error("wrong release matched")
	}
}

func TestSymbolicateLegacyReleaseFiles(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	for _, f := range []struct{ name, fixture string }{{"~/app.min.js", "app.min.js"}, {"~/app.min.js.map", "app.min.js.map"}} {
		if _, err := en.svc.UploadReleaseFile(bg(), agentCaller(), sourcemaps.ReleaseFileInput{Release: "web-app@1.0.0",
			Name: f.name, Content: readFixture(t, f.fixture)}); err != nil {
			t.Fatal(err)
		}
	}
	e := fixtureEvent(t, 2, false) // release files are organisation-wide
	if !en.svc.Symbolicate(bg(), e) {
		t.Fatal("not symbolicated")
	}
	checkSymbolicated(t, e, "release")
}

func TestSymbolicateNeverFails(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	broken := []byte(`{"version":3,"sources":["a.js"],"mappings":"!!!"}`)
	en.storeBundle(t, buildBundle(t, "",
		bundleEntry{"files/_/_/app.min.js.map", "~/app.min.js.map", "source_map",
			map[string]string{"debug-id": fixtureDebugID}, broken}), "", "web-app")
	e := fixtureEvent(t, 1, true)
	if en.svc.Symbolicate(bg(), e) {
		t.Fatal("broken map changed frames")
	}
	if fs := frames(t, e.Payload, "stacktrace"); fs[1]["function"] != "fc" || fs[1]["colno"] != float64(32007) {
		t.Errorf("frames changed: %v", fs)
	}
	errs := errorsOf(t, e.Payload)
	if len(errs) != 1 || errs[0]["type"] != "js_invalid_source" || errs[0]["url"] != "~/app.min.js.map" {
		t.Errorf("errors %v", errs)
	}

	// A valid map whose mappings do not cover the frame: js_invalid_sourcemap_location.
	en2 := newEnv(t, sourcemaps.Options{})
	tiny := []byte(`{"version":3,"sources":["a.js"],"names":[],"mappings":"AAAA"}`)
	en2.storeBundle(t, buildBundle(t, "",
		bundleEntry{"files/_/_/app.min.js.map", "~/app.min.js.map", "source_map",
			map[string]string{"debug-id": fixtureDebugID}, tiny}), "", "web-app")
	e = fixtureEvent(t, 1, true)
	if en2.svc.Symbolicate(bg(), e) {
		t.Fatal("changed")
	}
	errs = errorsOf(t, e.Payload)
	if len(errs) != 2 || errs[0]["type"] != "js_invalid_sourcemap_location" || errs[0]["row"] != float64(15) {
		t.Errorf("errors %v", errs)
	}

	// Non-JS events and garbage payloads are left alone.
	py := fixtureEvent(t, 1, true)
	py.Record.Platform = "python"
	if en2.svc.Symbolicate(bg(), py) {
		t.Error("python event symbolicated")
	}
	junk := fixtureEvent(t, 1, true)
	junk.Payload = []byte("not json")
	if en2.svc.Symbolicate(bg(), junk) || string(junk.Payload) != "not json" {
		t.Error("junk payload touched")
	}
}

func TestSymbolicateMissingBlob(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	en.storeBundle(t, fixtureBundle(t), "", "web-app")
	// A restore without the blob directory: the index row is there, the file is not.
	if err := en.blobs.Delete(bg(), sourcemaps.NSFiles, sha1hex(readFixture(t, "app.min.js.map"))); err != nil {
		t.Fatal(err)
	}
	e := fixtureEvent(t, 1, true)
	if en.svc.Symbolicate(bg(), e) {
		t.Fatal("changed without the map")
	}
	if errs := errorsOf(t, e.Payload); len(errs) != 1 || errs[0]["type"] != "js_no_source" {
		t.Errorf("errors %v", errs)
	}
	if !strings.Contains(string(e.Payload), `"function":"fc"`) {
		t.Error("frames lost")
	}
}
