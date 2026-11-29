package ingest

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// FuzzNormalizeItems feeds arbitrary payloads to every handled item normaliser and extractor: they must
// never panic and must always produce a payload that re-encodes as JSON.
func FuzzNormalizeItems(f *testing.F) {
	for _, s := range []string{
		`{"exception":{"values":[{"type":"E","stacktrace":{"frames":[{"lineno":1.5,"in_app":true}]}}]}}`,
		`{"exception":[{"value":3,"mechanism":{"handled":false}}],"threads":[{"crashed":true,"stacktrace":{"frames":[{}]}}]}`,
		`{"tags":[["a",1],["sentry:x","y"],[null,1]],"logentry":{"message":"%s and {}","params":[1,{"a":2}]}}`,
		`{"check_in_id":"9ec79c33-ec99-42ab-8353-589fcb2e04dc","monitor_slug":"A b","status":"ok","monitor_config":{"schedule":{"type":"interval","value":2.0,"unit":"hour"}}}`,
		`{"sid":"9ec79c33ec9942ab8353589fcb2e04dc","started":1764400000.5,"attrs":{"release":"r"},"status":"unhandled"}`,
		`{"aggregates":[{"started":"2026-11-29T07:00:00Z","exited":2}],"attrs":{"release":"r"}}`,
		`{"discarded_events":[{"reason":"a","category":"b","quantity":1}],"timestamp":"x"}`,
	} {
		f.Add([]byte(s))
	}
	files, _ := filepath.Glob(filepath.Join(fixturesDir, "*", "*", "body*.bin"))
	for _, fp := range files {
		raw, _ := os.ReadFile(fp)
		if len(raw) > 0 && raw[0] == 0x1f {
			if zr, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
				raw, _ = io.ReadAll(zr)
			}
		}
		p := NewParser(bytes.NewReader(raw), DefaultParseLimits())
		for {
			it, err := p.Next(keepHandled(1 << 20))
			if err != nil {
				break
			}
			if len(it.Payload) > 0 && len(it.Payload) < 32<<10 {
				f.Add(it.Payload)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, typ := range []ItemType{ItemEvent, ItemCheckIn, ItemSession, ItemSessions, ItemClientReport} {
			m, reason := decodeObject(data)
			if reason != "" {
				return
			}
			c := &envCtx{received: testNow, newID: func() string { return "00000000000000000000000000000001" }, headerTraceID: "t"}
			var kind OutcomeKind
			switch typ {
			case ItemEvent:
				kind, _ = normalizeEvent(m, c)
				if kind == "" {
					inferEventIP(m, "192.0.2.1")
					_ = extractEvent(m, testNow).Fields()
				}
			case ItemCheckIn:
				if kind, _ = normalizeCheckIn(m, c); kind == "" {
					_ = extractCheckIn(m).Fields()
				}
			case ItemSession:
				if kind, _ = normalizeSession(m, c); kind == "" {
					inferSessionIP(m, "192.0.2.1")
					_ = extractSession(m).Fields()
				}
			case ItemSessions:
				if kind, _ = normalizeSessions(m, c); kind == "" {
					for _, b := range extractSessions(m) {
						_ = b.Fields()
					}
				}
			case ItemClientReport:
				r, _, _ := clientReport(m, c)
				_ = r.Fields()
			}
			if _, err := json.Marshal(m); err != nil {
				t.Fatalf("%s: payload does not re-encode: %v", typ, err)
			}
		}
	})
}

// FuzzHandler posts arbitrary bodies (plain and gzip) through the whole pipeline: never a panic, never a
// 5xx, and the answer is always one of the statuses the spec allows for client input.
func FuzzHandler(f *testing.F) {
	f.Add([]byte("{}\n{\"type\":\"event\"}\n{}"), false)
	f.Add([]byte("{\"event_id\":\"9ec79c33ec9942ab8353589fcb2e04dc\"}\n{\"type\":\"session\",\"length\":2}\n{}"), true)
	f.Add([]byte("{\"dsn\":\"https://0123456789abcdef0123456789abcdef@h/1\"}\n"), false)
	e := newEnv(&testing.T{})
	f.Fuzz(func(t *testing.T, data []byte, compress bool) {
		e.t = t
		h := authHdr()
		if compress {
			data = gz(data)
			h["Content-Encoding"] = "gzip"
		}
		w := e.post("/api/1/envelope/", h, data)
		switch w.Code {
		case 200, 400, 401, 403, 413:
		default:
			t.Fatalf("status %d for client input: %s", w.Code, w.Body.String())
		}
		e.queue.reset()
		e.outcomes.reset()
	})
}
