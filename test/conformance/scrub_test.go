package conformance

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/ingest/scrub"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/test/conformance/runner"
)

// conformanceScrubber returns the Scrubber for a fixture: the conformance setup is the default rule sets
// (passwords, auth_headers, cookies, card_numbers) with privacy.scrubbing.ip from setup.ip, compliance mode
// none. It is the product scrubber (internal/modules/ingest/scrub); the runner never re-implements scrubbing.
func conformanceScrubber(s runner.Setup) ingest.Scrubber {
	on := true
	p := config.Privacy{Scrubbing: config.Scrubbing{
		Enabled:     &on,
		RuleSets:    config.DefaultRuleSets,
		Replacement: config.DefaultReplacement,
		IP:          s.IP,
	}}
	sc, err := scrub.New(p, config.ModeNone)
	if err != nil {
		panic("conformance scrubber: " + err.Error())
	}
	return sc
}

// TestScrubbedFixturesLeakNothing replays every fixture (all SDKs and encodings) through the real ingest
// handler with every rule set on and ip drop, and checks that no e-mail address, card number or client IP
// survives in the stored event payloads or session records.
func TestScrubbedFixturesLeakNothing(t *testing.T) {
	fixtures, errs := runner.LoadFixtures(fixturesDir(t))
	if len(errs) > 0 {
		t.Fatalf("fixtures: %v", errs)
	}
	on := true
	sc, err := scrub.New(config.Privacy{Scrubbing: config.Scrubbing{
		Enabled: &on, RuleSets: config.AllRuleSets, Replacement: config.DefaultReplacement, IP: config.IPDrop,
	}}, config.ModeNone) // mode none: the rule sets must do the work, not strict's removals
	if err != nil {
		t.Fatal(err)
	}
	email := regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)
	card := regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)
	ip := regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	events, emailsBefore := 0, 0
	for _, fx := range fixtures {
		for _, rf := range fx.Requests {
			if email.Match(rf.Body) { // uncompressed bodies only; enough to show there was something to scrub
				emailsBefore++
			}
		}
		h := &harness{mux: http.NewServeMux()}
		deps := ingest.Deps{Keys: newFakeKeys(fx), Queue: h, Quotas: unlimitedQuotas{}, Outcomes: h,
			Clock: fixedClock{fixtureClock}, Scrubber: sc}
		ingest.Mount(h.mux, ingest.NewHandler(deps, ingest.Options{}), "")
		srv := httptest.NewServer(h.mux)
		client := runner.NewFixtureClient()
		for _, rf := range fx.Requests {
			h.reset()
			if _, err := runner.Replay(client, srv.URL, rf, nil); err != nil {
				t.Errorf("%s %s: %v", fx.Scenario(), rf.Name, err)
				continue
			}
			for _, u := range h.units {
				var text string
				switch x := u.(type) {
				case *ingest.EventItem:
					events++
					text = string(x.Payload)
				case *ingest.SessionItem:
					text = fmt.Sprint(x.Record)
				default:
					continue
				}
				if m := email.FindString(text); m != "" {
					t.Errorf("%s %s: e-mail %s survived scrubbing", fx.Scenario(), rf.Name, m)
				}
				for _, loc := range ip.FindAllStringIndex(text, -1) {
					// A host inside a URL (http://127.0.0.1:port/app.js) is the server, not the client.
					if loc[0] < 2 || text[loc[0]-2:loc[0]] != "//" {
						t.Errorf("%s %s: IP %s survived ip: drop", fx.Scenario(), rf.Name, text[loc[0]:loc[1]])
					}
				}
				for _, m := range card.FindAllString(text, -1) {
					if luhnDigits(m) {
						t.Errorf("%s %s: card-like %q survived scrubbing", fx.Scenario(), rf.Name, m)
					}
				}
			}
		}
		client.CloseIdleConnections()
		srv.Close()
	}
	if events == 0 || emailsBefore == 0 {
		t.Fatalf("checked %d events (%d fixture bodies with e-mails): the test saw nothing to scrub", events, emailsBefore)
	}
}

// luhnDigits reports whether the digits of s (13–19 of them) pass the Luhn check.
func luhnDigits(s string) bool {
	var d []int
	for _, c := range s {
		if c >= '0' && c <= '9' {
			d = append(d, int(c-'0'))
		}
	}
	if len(d) < 13 || len(d) > 19 {
		return false
	}
	sum := 0
	for i := range d {
		n := d[len(d)-1-i]
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}
