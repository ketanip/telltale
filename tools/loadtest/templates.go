package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/ketanip/telltale/test/conformance/runner"
)

// Placeholders are fixed width, so an item's "length" stays right after they are filled in.
const (
	phEventID = "ZQEVZZZZZZZZZZZZZZZZZZZZZZZZZZZZ" // 32: event_id (hex)
	phSID     = "ZQSIZZZZZZZZZZZZZZZZZZZZZZZZZZZZ" // 32: session sid, check_in_id (hex)
	phTS      = "ZQTSZZZZZZZZZZZZZZZZZZZZ"         // 24: RFC 3339 with milliseconds, UTC
	phFP      = "ZQFPZZZZ"                         // 8: grouping variant appended to the exception type
	phMon     = "ZQMOZZZZ"                         // 8: monitor slug of a check-in
)

// class groups templates for the traffic mix.
type class string

const (
	clsPyError    class = "py_error"
	clsNodeError  class = "node_error"
	clsJSError    class = "js_error"
	clsJSMinified class = "js_minified"
	clsCheckIn    class = "checkin"
	clsSession    class = "session"
)

// fixtureUse lists the fixture requests replayed and their class.
var fixtureUse = []struct {
	scenario string
	request  string // request file name
	cls      class
}{
	{"python/exception", "request.json", clsPyError},
	{"python/message", "request.json", clsPyError},
	{"node/exception", "request-2.json", clsNodeError},
	{"node/message", "", clsNodeError},
	{"browser/exception", "", clsJSError},
	{"browser/exception_uncaught", "", clsJSError},
	{"browser/exception_minified", "request.json", clsJSMinified},
	{"python/cron_checkin", "", clsCheckIn},
	{"node/cron_checkin", "", clsCheckIn},
	{"python/sessions", "", clsSession},
	{"node/sessions", "", clsSession},
	{"browser/sessions", "", clsSession},
}

// sdkProject maps an SDK to the project slug it sends to.
var sdkProject = map[string]string{"python": "lt-python", "node": "lt-node", "browser": "lt-web"}

// tmpl is one replayable request with placeholders in its (decompressed) body.
type tmpl struct {
	name     string
	cls      class
	sdk      string
	path     string
	rawQuery string
	header   http.Header
	body     []byte
	evid     []int // offsets of phEventID
	sid      []int
	ts       []int
	fp       []int
	mon      []int
	gzipped  bool // the SDK compressed this body
}

// loadTemplates reads the fixtures and builds templates for the given keys (sdk -> public key, project id).
func loadTemplates(root string, keys map[string]projectKey) ([]*tmpl, error) {
	fixtures, errs := runner.LoadFixtures(root)
	if len(fixtures) == 0 {
		return nil, fmt.Errorf("no fixtures under %s: %v", root, errs)
	}
	byName := map[string]*runner.Fixture{}
	for _, f := range fixtures {
		byName[f.Scenario()] = f
	}
	var out []*tmpl
	for _, u := range fixtureUse {
		fx := byName[u.scenario]
		if fx == nil {
			return nil, fmt.Errorf("fixture %s missing", u.scenario)
		}
		for _, rf := range fx.Requests {
			if rf.Method != http.MethodPost || len(rf.Body) == 0 || (u.request != "" && rf.Name != u.request) {
				continue
			}
			pk, ok := keys[fx.SDK]
			if !ok {
				return nil, fmt.Errorf("no project key for sdk %s", fx.SDK)
			}
			t, err := buildTemplate(fx, rf, u.cls, pk)
			if err != nil {
				return nil, fmt.Errorf("%s/%s: %w", u.scenario, rf.Name, err)
			}
			if t != nil {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func buildTemplate(fx *runner.Fixture, rf *runner.RequestFile, cls class, pk projectKey) (*tmpl, error) {
	ce := rf.Header.Get("Content-Encoding")
	raw, err := decodeFixtureBody(ce, rf.Body)
	if err != nil {
		return nil, err
	}
	oldKey := rf.PublicKey()
	body, kinds, err := rewriteEnvelope(raw, oldKey, pk.PublicKey)
	if err != nil {
		return nil, err
	}
	// Keep only templates whose items match the class (node/exception also sends a session first, etc.).
	want := map[class]string{clsPyError: "event", clsNodeError: "event", clsJSError: "event", clsJSMinified: "event",
		clsCheckIn: "check_in", clsSession: "session"}[cls]
	if !strings.Contains(kinds, want) {
		return nil, nil
	}
	h := http.Header{}
	for k, vs := range rf.Header {
		switch http.CanonicalHeaderKey(k) {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Content-Encoding":
			continue
		}
		for _, v := range vs {
			h.Add(k, strings.ReplaceAll(v, oldKey, pk.PublicKey))
		}
	}
	t := &tmpl{
		name:     fx.Scenario() + "/" + strings.TrimSuffix(rf.Name, ".json"),
		cls:      cls,
		sdk:      fx.SDK,
		path:     fmt.Sprintf("/api/%d/envelope/", pk.ProjectID),
		rawQuery: strings.ReplaceAll(rf.RawQuery, oldKey, pk.PublicKey),
		header:   h,
		body:     body,
		gzipped:  ce != "" || (len(rf.Body) > 2 && rf.Body[0] == 0x1f && rf.Body[1] == 0x8b),
	}
	t.evid = offsets(body, phEventID)
	t.sid = offsets(body, phSID)
	t.ts = offsets(body, phTS)
	t.fp = offsets(body, phFP)
	t.mon = offsets(body, phMon)
	return t, nil
}

func offsets(b []byte, ph string) []int {
	var out []int
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte(ph))
		if j < 0 {
			return out
		}
		out = append(out, i+j)
		i += j + len(ph)
	}
}

func decodeFixtureBody(ce string, body []byte) ([]byte, error) {
	if ce == "br" {
		return nil, fmt.Errorf("brotli fixtures are not used")
	}
	return gunzipMaybe(body)
}

// rewriteEnvelope puts placeholders into the envelope and its event, check-in and session items, swaps the
// public key, and returns the new body and the item types it carries.
func rewriteEnvelope(raw []byte, oldKey, newKey string) ([]byte, string, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	line, err := br.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, "", err
	}
	var hdr map[string]any
	if err := unmarshal(bytes.TrimSpace(line), &hdr); err != nil {
		return nil, "", fmt.Errorf("envelope header: %w", err)
	}
	if _, ok := hdr["event_id"]; ok {
		hdr["event_id"] = phEventID
	}
	if _, ok := hdr["sent_at"]; ok {
		hdr["sent_at"] = phTS
	}
	var out bytes.Buffer
	writeJSONLine(&out, hdr)
	var kinds []string
	for {
		hl, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(hl)
		if len(trimmed) == 0 {
			if err != nil {
				break
			}
			continue
		}
		var ih map[string]any
		if jerr := unmarshal(trimmed, &ih); jerr != nil {
			return nil, "", fmt.Errorf("item header: %w", jerr)
		}
		var payload []byte
		if l, ok := ih["length"].(json.Number); ok {
			n, _ := l.Int64()
			payload = make([]byte, n)
			if _, err := io.ReadFull(br, payload); err != nil {
				return nil, "", err
			}
			if b, perr := br.Peek(1); perr == nil && b[0] == '\n' {
				_, _ = br.ReadByte()
			}
		} else {
			payload, _ = br.ReadBytes('\n')
			payload = bytes.TrimRight(payload, "\n")
		}
		typ, _ := ih["type"].(string)
		kinds = append(kinds, typ)
		payload, rerr := rewriteItem(typ, payload)
		if rerr != nil {
			return nil, "", fmt.Errorf("item %s: %w", typ, rerr)
		}
		if _, ok := ih["length"]; ok {
			ih["length"] = len(payload)
		}
		writeJSONLine(&out, ih)
		out.Write(payload)
		out.WriteByte('\n')
		if err != nil {
			break
		}
	}
	return bytes.ReplaceAll(out.Bytes(), []byte(oldKey), []byte(newKey)), strings.Join(kinds, ","), nil
}

func rewriteItem(typ string, payload []byte) ([]byte, error) {
	switch typ {
	case "event", "check_in", "session":
	default:
		return payload, nil
	}
	var m map[string]any
	if err := unmarshal(payload, &m); err != nil {
		return nil, err
	}
	switch typ {
	case "event":
		m["event_id"] = phEventID
		m["timestamp"] = phTS
		varied := false
		if exc, ok := m["exception"].(map[string]any); ok {
			if vals, ok := exc["values"].([]any); ok && len(vals) > 0 {
				if last, ok := vals[len(vals)-1].(map[string]any); ok {
					if t, ok := last["type"].(string); ok {
						last["type"] = t + phFP
						varied = true
					}
				}
			}
		}
		if !varied {
			switch msg := m["message"].(type) {
			case string:
				m["message"] = msg + " " + phFP
				varied = true
			case map[string]any:
				if f, ok := msg["formatted"].(string); ok {
					msg["formatted"] = f + " " + phFP
					varied = true
				}
			}
		}
		if le, ok := m["logentry"].(map[string]any); ok && !varied {
			if f, ok := le["message"].(string); ok {
				le["message"] = f + " " + phFP
			}
			if f, ok := le["formatted"].(string); ok {
				le["formatted"] = f + " " + phFP
			}
		}
	case "check_in":
		m["check_in_id"] = phSID
		m["monitor_slug"] = phMon
	case "session":
		m["sid"] = phSID
		m["started"] = phTS
		m["timestamp"] = phTS
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func unmarshal(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(v)
}

func writeJSONLine(w *bytes.Buffer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // Encode adds the newline
}

func fixturesRoot(repo string) string { return filepath.Join(repo, "test", "conformance", "fixtures") }
