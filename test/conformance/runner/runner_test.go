package runner

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fixturesRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	return filepath.Join(filepath.Dir(file), "..", "fixtures")
}

// TestExpectFiles validates every expect.yml against the schema and its fixture directory, and reports all
// errors at once.
func TestExpectFiles(t *testing.T) {
	fixtures, errs := LoadFixtures(fixturesRoot(t))
	if len(errs) > 0 {
		t.Fatalf("%d expect.yml problem(s):\n  %s", len(errs), strings.Join(errs, "\n  "))
	}
	if len(fixtures) == 0 {
		t.Fatal("no fixtures found")
	}
	t.Logf("%d fixtures, all expect.yml valid", len(fixtures))
}

func TestParseExpectReportsAllErrors(t *testing.T) {
	src := `
version: 2
scenario: python/x
description: d
bogus: 1
setup: {key: lost, ip: keep}
requests:
  - file: request.json
    response: {status: 200, body: idd, detail: x}
    items:
      - {type: event, outcome: eaten, reason: r}
    events:
      - not_a_field: 1
        level: $nope
        frame.lineno: null
        tags: [a]
        timestamp: yesterday
        exception.type: "$re:("
`
	_, errs := ParseExpect("x.yml", []byte(src))
	joined := strings.Join(errs, "\n")
	for _, want := range []string{
		"version: must be 1",
		`unknown key "bogus"`,
		`setup.key: "lost" is not one of`,
		`body: "idd" is not one of`,
		"detail: only allowed with body: error",
		`outcome: "eaten" is not one of`,
		`unknown record field "not_a_field"`,
		`unknown matcher "$nope"`,
		"null is not allowed",
		"tags: must be a map",
		`"yesterday" is not RFC 3339`,
		"bad regular expression",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing error %q in:\n%s", want, joined)
		}
	}
}

func TestMatchers(t *testing.T) {
	env := MatchEnv{HeaderEventID: "abc", ClientIP: "127.0.0.1"}
	ts := time.Date(2026, 11, 29, 7, 24, 53, 512_366_000, time.UTC)
	ip := "x"
	rec := map[string]any{
		"event_id":     "abc",
		"level":        "error",
		"frame.lineno": int64(63),
		"duration":     12.5,
		"handled":      true,
		"timestamp":    ts,
		"tags":         map[string]string{"feature": "checkout", "level": "error"},
		"fingerprint":  []string{"payment-gateway", "timeout"},
		"user.ip":      &ip,
		"debug_ids":    []map[string]any{{"code_file": "http://127.0.0.1:1/app.min.js", "debug_id": "f8895ef9-13c7-40d2-b8be-5a6a9153f4b3"}},
		"discarded": []map[string]any{
			{"reason": "a", "category": "error", "quantity": int64(1)},
			{"reason": "b", "category": "error", "quantity": int64(2)},
		},
		"ip_address": "127.0.0.1",
	}
	ok := []struct {
		name string
		want any
	}{
		{"event_id", "$header_event_id"},
		{"level", "error"},
		{"level", "$re:err.*"},
		{"frame.lineno", 63},
		{"frame.lineno", 63.0},
		{"duration", 12.5},
		{"handled", true},
		{"timestamp", "2026-11-29T07:24:53.512Z"},
		{"timestamp", "$any"},
		{"tags", map[string]any{"feature": "checkout", "region": "$absent"}},
		{"fingerprint", []any{"payment-gateway", "timeout"}},
		{"missing", "$absent"},
		{"debug_ids", []any{map[string]any{"code_file": `$re:http://127\.0\.0\.1:\d+/app\.min\.js`, "debug_id": "$any"}}},
		{"discarded", []any{
			map[string]any{"reason": "b", "category": "error", "quantity": 2},
			map[string]any{"reason": "a", "category": "error", "quantity": 1},
		}},
		{"ip_address", "$client_ip"},
	}
	for _, c := range ok {
		if ms := MatchField(c.name, c.name, c.want, rec, env); len(ms) > 0 {
			t.Errorf("%s %v: unexpected mismatch %v", c.name, c.want, ms)
		}
	}
	bad := []struct {
		name string
		want any
	}{
		{"level", "warning"},
		{"level", "$re:err"}, // anchored
		{"level", "$absent"},
		{"missing", "$any"},
		{"frame.lineno", "63"},
		{"timestamp", "2026-11-29T07:24:53.600Z"},
		{"tags", map[string]any{"feature": "other"}},
		{"tags", map[string]any{"level": "$absent"}},
		{"fingerprint", []any{"timeout", "payment-gateway"}},
		{"discarded", []any{map[string]any{"reason": "a", "category": "error", "quantity": 1}}},
		{"event_id", "$$header_event_id"},
	}
	for _, c := range bad {
		if ms := MatchField(c.name, c.name, c.want, rec, env); len(ms) == 0 {
			t.Errorf("%s %v: expected a mismatch", c.name, c.want)
		}
	}
	lit := map[string]any{"message": "$100 off"}
	if ms := MatchField("message", "message", "$$100 off", lit, env); len(ms) > 0 {
		t.Errorf("$$ escape: %v", ms)
	}
}

func TestDecodeEnvelope(t *testing.T) {
	body := []byte("{\"event_id\":\"9EC79C33-EC99-42AB-8353-589FCB2E04DC\"}\n{\"type\":\"event\"}\n{}\n" +
		"{\"type\":\"attachment\",\"length\":3}\na\nb\n{\"type\":\"session\"}\n{\"sid\":\"x\"}")
	env, err := DecodeEnvelope("", body)
	if err != nil {
		t.Fatal(err)
	}
	if env.EventID != "9ec79c33ec9942ab8353589fcb2e04dc" {
		t.Errorf("event id %q", env.EventID)
	}
	if got := strings.Join(env.ItemTypes, ","); got != "event,attachment,session" {
		t.Errorf("items %q", got)
	}
}
