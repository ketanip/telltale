package filters

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

const fixturesDir = "../../../../test/conformance/fixtures"

type fixtureEvent struct {
	name    string // sdk/scenario/request file
	event   map[string]any
	httpUA  string
	sdkKind string // browser, node, python
}

// loadFixtureEvents reads every captured request (read-only), decodes gzip bodies and returns the event
// items. Requests with other encodings (br, zstd) are skipped: the same scenarios exist uncompressed.
func loadFixtureEvents(t *testing.T) []fixtureEvent {
	t.Helper()
	var out []fixtureEvent
	for _, sdk := range []string{"browser", "node", "python"} {
		dirs, err := os.ReadDir(filepath.Join(fixturesDir, sdk))
		if err != nil {
			t.Skipf("fixtures not available: %v", err)
		}
		for _, d := range dirs {
			if !d.IsDir() || strings.HasPrefix(d.Name(), "_") {
				continue
			}
			dir := filepath.Join(fixturesDir, sdk, d.Name())
			reqs, _ := filepath.Glob(filepath.Join(dir, "request*.json"))
			sort.Strings(reqs)
			for _, rf := range reqs {
				bodyFile := strings.Replace(rf, "request", "body", 1)
				bodyFile = strings.TrimSuffix(bodyFile, ".json") + ".bin"
				rb, err := os.ReadFile(rf)
				if err != nil {
					continue
				}
				body, err := os.ReadFile(bodyFile)
				if err != nil || len(body) == 0 {
					continue // OPTIONS preflights have no body
				}
				var req struct {
					Headers map[string][]string `json:"headers"`
				}
				if json.Unmarshal(rb, &req) != nil {
					continue
				}
				switch enc := strings.ToLower(first(req.Headers["Content-Encoding"])); enc {
				case "", "identity":
				case "gzip":
					zr, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						continue
					}
					if body, err = io.ReadAll(zr); err != nil {
						continue
					}
				default:
					continue
				}
				for i, p := range envelopeEvents(body) {
					out = append(out, fixtureEvent{
						name:    sdk + "/" + d.Name() + "/" + filepath.Base(rf) + "#" + string(rune('0'+i)),
						event:   p,
						httpUA:  first(req.Headers["User-Agent"]),
						sdkKind: sdk,
					})
				}
			}
		}
	}
	if len(out) == 0 {
		t.Skip("no fixture events found")
	}
	return out
}

func first(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return l[0]
}

// envelopeEvents returns the payloads of the "event" items of one envelope (minimal framing parser).
func envelopeEvents(b []byte) []map[string]any {
	var out []map[string]any
	line := func() []byte {
		i := bytes.IndexByte(b, '\n')
		var l []byte
		if i < 0 {
			l, b = b, nil
		} else {
			l, b = b[:i], b[i+1:]
		}
		return l
	}
	line() // envelope header
	for len(b) > 0 {
		var h struct {
			Type   string `json:"type"`
			Length *int   `json:"length"`
		}
		hl := line()
		if len(bytes.TrimSpace(hl)) == 0 {
			continue
		}
		if json.Unmarshal(hl, &h) != nil {
			break
		}
		var payload []byte
		if h.Length != nil && *h.Length <= len(b) {
			payload, b = b[:*h.Length], b[*h.Length:]
			if len(b) > 0 && b[0] == '\n' {
				b = b[1:]
			}
		} else {
			payload = line()
		}
		if h.Type == "event" {
			dec := json.NewDecoder(bytes.NewReader(payload))
			dec.UseNumber()
			var m map[string]any
			if dec.Decode(&m) == nil {
				out = append(out, m)
			}
		}
	}
	return out
}

// TestFixtureEventsDefaultSettings: none of the real captured events is filtered with the zero config or with
// DefaultConfig (extensions + crawlers). That is the "never break an SDK" guarantee for a fresh project.
func TestFixtureEventsDefaultSettings(t *testing.T) {
	events := loadFixtureEvents(t)
	t.Logf("%d fixture events", len(events))
	f := New()
	for _, cfg := range []FilterConfig{{}, DefaultConfig()} {
		c := Compile(cfg)
		for _, fe := range events {
			name, ok := f.FilterEvent(context.Background(), ingest.FilterInput{
				Key: ingest.KeyInfo{FilterConfig: c}, Event: fe.event, UserAgent: fe.httpUA})
			if ok {
				t.Errorf("%s filtered as %s with %+v", fe.name, name, cfg)
			}
		}
	}
}

// TestFixtureEventsAllFiltersOn: with every toggle on (default legacy rules, no patterns, no hashes), the only
// expected hits are browser events captured on 127.0.0.1 (request.url is loopback), filtered as "localhost".
// Node and Python fixtures carry no request URL, no browser UA and an SDK User-Agent: never filtered.
func TestFixtureEventsAllFiltersOn(t *testing.T) {
	events := loadFixtureEvents(t)
	c := Compile(FilterConfig{BrowserExtensions: true, Localhost: true, WebCrawlers: true, LegacyBrowsers: true})
	f := New()
	filtered := 0
	for _, fe := range events {
		name, ok := f.FilterEvent(context.Background(), ingest.FilterInput{
			Key: ingest.KeyInfo{FilterConfig: c}, Event: fe.event, UserAgent: fe.httpUA})
		hasLoopbackURL := false
		if req := asMap(fe.event["request"]); req != nil {
			u, _ := req["url"].(string)
			hasLoopbackURL = isLoopbackHost(urlHost(u))
		}
		switch {
		case ok && (fe.sdkKind != "browser" || name != NameLocalhost):
			t.Errorf("%s: unexpectedly filtered as %s", fe.name, name)
		case ok:
			filtered++
		case hasLoopbackURL:
			t.Errorf("%s: loopback request URL not filtered", fe.name)
		}
	}
	t.Logf("%d of %d fixture events filtered as localhost (browser events from 127.0.0.1)", filtered, len(events))
}

// TestFixtureEventsFeedLegacyQ18: Python and Node events have no browser data, so the HTTP User-Agent fallback
// (Q18) sees "sentry.python/..." or "node" and filters nothing.
func TestFixtureEventsFeedLegacyQ18(t *testing.T) {
	c := Compile(FilterConfig{LegacyBrowsers: true})
	for _, fe := range loadFixtureEvents(t) {
		if _, ok := New().FilterEvent(context.Background(), ingest.FilterInput{
			Key: ingest.KeyInfo{FilterConfig: c}, Event: fe.event, UserAgent: fe.httpUA}); ok {
			t.Errorf("%s: filtered as legacy browser (http UA %q)", fe.name, fe.httpUA)
		}
	}
}
