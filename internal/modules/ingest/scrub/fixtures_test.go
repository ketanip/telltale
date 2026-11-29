package scrub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
)

const fixturesRoot = "../../../../test/conformance/fixtures"

// fixtureEvents returns the event payloads of every uncompressed captured fixture body.
func fixtureEvents(t testing.TB) map[string][]byte {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(fixturesRoot, "*", "*", "body*.bin"))
	out := map[string][]byte{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) == 0 || raw[0] != '{' {
			continue // compressed body
		}
		r := bufio.NewReader(bytes.NewReader(raw))
		if _, err := r.ReadBytes('\n'); err != nil { // envelope header
			continue
		}
		for i := 0; ; i++ {
			hdrLine, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(hdrLine)) == 0 {
				break
			}
			var hdr struct {
				Type   string `json:"type"`
				Length *int   `json:"length"`
			}
			if json.Unmarshal(hdrLine, &hdr) != nil {
				break
			}
			var payload []byte
			if hdr.Length != nil {
				payload = make([]byte, *hdr.Length)
				if _, err := ioReadFull(r, payload); err != nil {
					break
				}
				_, _ = r.ReadByte() // trailing newline
			} else {
				payload, _ = r.ReadBytes('\n')
			}
			if hdr.Type == "event" {
				out[p+"#"+strconv.Itoa(i)] = bytes.TrimSpace(payload)
			}
			if err != nil {
				break
			}
		}
	}
	if len(out) < 5 {
		t.Fatalf("found only %d fixture events under %s", len(out), fixturesRoot)
	}
	return out
}

func ioReadFull(r *bufio.Reader, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := r.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// plant adds made-up PII and secrets to an event in the places SDKs put them.
func plant(m map[string]any) {
	set := func(parent map[string]any, k string, v any) map[string]any {
		if parent[k] == nil {
			parent[k] = map[string]any{}
		}
		c, _ := parent[k].(map[string]any)
		if c == nil {
			c = map[string]any{}
			parent[k] = c
		}
		return c
	}
	extra := set(m, "extra", nil)
	extra["password"] = "hunter2-made-up"
	extra["note"] = "contact jane.doe@example.com, card 4111 1111 1111 1111, ssn 123-45-6789"
	extra["card_number"] = json.Number("5555555555554444")
	req := set(m, "request", nil)
	req["url"] = "https://shop.example.com/pay?email=jane.doe%40example.com&token=abc123"
	req["query_string"] = "email=jane.doe%40example.com&token=abc123"
	req["headers"] = map[string]any{"Authorization": "Bearer made.up.token", "Cookie": "sid=abc", "Accept": "*/*"}
	req["cookies"] = map[string]any{"sid": "abc"}
	req["data"] = map[string]any{"password": "p", "card": "4111111111111111"}
	user := set(m, "user", nil)
	user["email"] = "jane.doe@example.com"
	tags := set(m, "tags", nil)
	tags["customer"] = "jane.doe@example.com"
	if ex := set(m, "exception", nil); ex != nil {
		if vals, ok := ex["values"].([]any); ok {
			for _, v := range vals {
				e, _ := v.(map[string]any)
				if e == nil {
					continue
				}
				e["value"] = "declined 4111111111111111 for jane.doe@example.com"
				st, _ := e["stacktrace"].(map[string]any)
				for _, f := range getList(st, "frames") {
					if fr, ok := f.(map[string]any); ok {
						fr["vars"] = map[string]any{"password": "p", "email": "jane.doe@example.com", "n": "1999"}
					}
				}
			}
		}
	}
	m["breadcrumbs"] = map[string]any{"values": []any{
		map[string]any{"message": "login jane.doe@example.com", "data": map[string]any{"api_key": "k"}},
	}}
}

var (
	leakEmail    = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)
	leakPlanted  = []string{"hunter2-made-up", "made.up.token", "abc123", "123-45-6789", "jane.doe%40example.com"}
	identityKeys = map[string]bool{"event_id": true, "release": true, "dist": true, "environment": true, "sdk": true,
		"fingerprint": true, "modules": true, "debug_meta": true, "filename": true, "abs_path": true, "module": true,
		"function": true, "context_line": true, "pre_context": true, "post_context": true, "type": true}
)

// leaks walks the scrubbed payload and reports any email, card number, planted secret, or a value under a
// password-like key that is not the replacement.
func leaks(path string, v any, sensitiveKey bool, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, cv := range x {
			if identityKeys[k] {
				continue
			}
			lk := strings.ToLower(k)
			sens := strings.Contains(lk, "password") || strings.Contains(lk, "token") || strings.Contains(lk, "secret") ||
				strings.Contains(lk, "api_key") || lk == "authorization" || lk == "cookie"
			leaks(path+"."+k, cv, sens, out)
		}
	case []any:
		for i, e := range x {
			leaks(path+"["+strconv.Itoa(i)+"]", e, sensitiveKey, out)
		}
	case string:
		if sensitiveKey && x != F {
			*out = append(*out, path+": sensitive key kept "+x)
		}
		if leakEmail.MatchString(x) {
			*out = append(*out, path+": email "+x)
		}
		if _, found := replaceCards(x, F); found {
			*out = append(*out, path+": card number "+x)
		}
		for _, p := range leakPlanted {
			if strings.Contains(x, p) {
				*out = append(*out, path+": planted secret "+x)
			}
		}
	case json.Number:
		if isCardNumber(string(x)) {
			*out = append(*out, path+": card number "+string(x))
		}
	}
}

// TestFixtureEventsLeakNothing plants made-up PII into every captured fixture event and checks that no
// e-mail, card number or password value survives scrubbing with every rule set on, in every mode.
func TestFixtureEventsLeakNothing(t *testing.T) {
	events := fixtureEvents(t)
	for _, mode := range config.ComplianceModes {
		s := mustNew(t, config.AllRuleSets, mode, func(c *config.Scrubbing) { c.IP = config.IPDrop })
		for name, raw := range events {
			m := decode(t, string(raw))
			plant(m)
			var before []string
			leaks("", m, false, &before)
			if len(before) < 10 {
				t.Fatalf("%s: leak check found only %d planted values before scrubbing", name, len(before))
			}
			s.Scrub(context.Background(), ingest.ScrubInput{Type: ingest.ItemEvent, Payload: m})
			var found []string
			leaks("", m, false, &found)
			if u := getMap(m, "user"); u != nil && u["ip_address"] != nil {
				found = append(found, "user.ip_address kept under drop")
			}
			for _, f := range found {
				t.Errorf("%s %s: %s", mode, filepath.Base(filepath.Dir(name)), f)
			}
		}
	}
}

// TestFixtureEventsDefaultsKeepCodeIdentity checks the default rule sets leave the grouping inputs of captured
// events unchanged.
func TestFixtureEventsDefaultsKeepCodeIdentity(t *testing.T) {
	s := mustNew(t, config.DefaultRuleSets, config.ModeNone, nil)
	for name, raw := range fixtureEvents(t) {
		before := decode(t, string(raw))
		after := decode(t, string(raw))
		s.Scrub(context.Background(), ingest.ScrubInput{Type: ingest.ItemEvent, Payload: after})
		for _, k := range []string{"event_id", "release", "environment", "sdk", "fingerprint", "exception", "threads"} {
			if encode(t, map[string]any{k: before[k]}) != encode(t, map[string]any{k: after[k]}) {
				t.Errorf("%s: %s changed by default scrubbing", name, k)
			}
		}
	}
}

func BenchmarkScrubFixtureEvent(b *testing.B) {
	raw := fixtureEvents(b)
	var payload []byte
	for name, p := range raw {
		if strings.Contains(name, "node/exception") || strings.Contains(name, filepath.Join("node", "exception")) {
			payload = p
		}
	}
	if payload == nil {
		b.Fatal("node/exception event not found")
	}
	cases := []struct {
		name string
		sets []string
		mode string
		ip   string
		pii  bool
	}{
		{"defaults/clean", config.DefaultRuleSets, config.ModeNone, config.IPKeep, false},
		{"all/clean", config.AllRuleSets, config.ModeStrict, config.IPDrop, false},
		{"all/planted", config.AllRuleSets, config.ModeStrict, config.IPDrop, true},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			s := mustNew(b, c.sets, c.mode, func(sc *config.Scrubbing) { sc.IP = c.ip })
			// Decoding is not part of the scrubber's cost: prepare fresh payloads outside the timer.
			ms := make([]map[string]any, b.N)
			for i := range ms {
				ms[i] = decode(b, string(payload))
				if c.pii {
					plant(ms[i])
				}
			}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s.Scrub(ctx, ingest.ScrubInput{Type: ingest.ItemEvent, Payload: ms[i]})
			}
		})
	}
}
