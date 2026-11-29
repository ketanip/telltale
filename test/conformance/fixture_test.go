package conformance

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/test/conformance/runner"
)

// fixtureClock is the fixed receive time of fixture mode. It lies inside the 29 Nov 2026 capture window
// (07:24:52–07:25:03 UTC), so no clock-drift correction or timestamp clamping kicks in.
var fixtureClock = time.Date(2026, 11, 29, 7, 25, 0, 0, time.UTC)

// fixtureClientIP is the address the in-process test server sees as the TCP peer.
const fixtureClientIP = "127.0.0.1"

func fixturesDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	return filepath.Join(filepath.Dir(file), "fixtures")
}

// TestFixtures replays every captured fixture against an in-process ingest handler with recording fakes
// behind its ports and checks each request against expect.yml.
func TestFixtures(t *testing.T) {
	fixtures, errs := runner.LoadFixtures(fixturesDir(t))
	if len(errs) > 0 {
		t.Fatalf("expect.yml validation failed, nothing replayed (%d problem(s)):\n  %s", len(errs),
			strings.Join(errs, "\n  "))
	}
	for _, fx := range fixtures {
		t.Run(fx.Scenario(), func(t *testing.T) {
			if fx.Expect.Pending != "" {
				t.Skip("pending: " + fx.Expect.Pending)
			}
			runFixture(t, fx)
		})
	}
}

func runFixture(t *testing.T, fx *runner.Fixture) {
	h := newHarness(fx)
	srv := httptest.NewServer(h.mux)
	defer srv.Close()
	client := runner.NewFixtureClient()
	defer client.CloseIdleConnections()

	for i, rf := range fx.Requests {
		re := &fx.Expect.Requests[i]
		h.reset()
		resp, err := runner.Replay(client, srv.URL, rf, nil)
		if err != nil {
			t.Errorf("%s %s: request failed: %v", fx.Scenario(), rf.Name, err)
			continue
		}
		for _, line := range runner.CheckRequest(fx, rf, re, h.observation(resp), fixtureClientIP) {
			t.Error(line)
		}
	}
}

// harness wires one fixture's ingest handler to recording fakes.
type harness struct {
	mux      *http.ServeMux
	mu       sync.Mutex
	enqueues int
	units    []ingest.WorkUnit
	batches  []ingest.OutcomeBatch
	problems []string
}

func newHarness(fx *runner.Fixture) *harness {
	h := &harness{mux: http.NewServeMux()}
	keys := newFakeKeys(fx)
	deps := ingest.Deps{
		Keys:     keys,
		Queue:    h,
		Quotas:   unlimitedQuotas{},
		Outcomes: h,
		Clock:    fixedClock{fixtureClock},
		Scrubber: conformanceScrubber(fx.Expect.Setup),
	}
	ingest.Mount(h.mux, ingest.NewHandler(deps, ingest.Options{}), "")
	return h
}

func (h *harness) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enqueues, h.units, h.batches, h.problems = 0, nil, nil, nil
}

// TryEnqueue implements ingest.Queue: it records the units and always accepts (large queue).
func (h *harness) TryEnqueue(units []ingest.WorkUnit) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enqueues++
	if h.enqueues > 1 {
		h.problems = append(h.problems, "Queue.TryEnqueue called more than once for one request")
	}
	h.units = append(h.units, units...)
	return true
}

// RecordOutcomes implements ingest.OutcomeRecorder.
func (h *harness) RecordOutcomes(_ context.Context, b ingest.OutcomeBatch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.batches = append(h.batches, b)
	if len(h.batches) > 1 {
		h.problems = append(h.problems, "OutcomeRecorder.RecordOutcomes called more than once for one request")
	}
}

func (h *harness) observation(resp *runner.Response) *runner.Observation {
	h.mu.Lock()
	defer h.mu.Unlock()
	obs := &runner.Observation{Response: resp, Records: map[string][]map[string]any{},
		Problems: append([]string(nil), h.problems...)}
	if len(h.batches) > 0 {
		obs.OutcomesRecorded = true
		b := h.batches[len(h.batches)-1]
		if b.Status != resp.Status {
			obs.Problems = append(obs.Problems, fmt.Sprintf("OutcomeBatch.Status %d but the response was %d",
				b.Status, resp.Status))
		}
		for _, o := range b.Outcomes {
			obs.Outcomes = append(obs.Outcomes, runner.ObservedOutcome{Index: o.ItemIndex, Type: o.ItemType,
				Kind: string(o.Kind), Reason: o.Reason})
		}
	}
	for _, u := range h.units {
		list := runner.ListForItemType(string(u.Type()))
		if list == "" {
			obs.Problems = append(obs.Problems, fmt.Sprintf("work unit of unexpected type %q", u.Type()))
			continue
		}
		obs.Records[list] = append(obs.Records[list], u.Records()...)
	}
	return obs
}

// fakeKeys is the KeyResolver: the fixture's project id with the public key(s) found in its auth, set up
// per expect.yml `setup`.
type fakeKeys struct {
	projectID int64
	keys      map[string]ingest.KeyInfo
	origins   []string
}

func newFakeKeys(fx *runner.Fixture) *fakeKeys {
	s := fx.Expect.Setup
	origins := []string{"*"}
	if s.AllowedOrigins != nil {
		origins = s.AllowedOrigins
	}
	fk := &fakeKeys{keys: map[string]ingest.KeyInfo{}, origins: origins}
	for _, rf := range fx.Requests {
		if pid := rf.ProjectID(); pid != 0 {
			fk.projectID = pid
		}
		k := rf.PublicKey()
		if k == "" || s.Key == "unknown" {
			continue
		}
		fk.keys[strings.ToLower(k)] = ingest.KeyInfo{
			KeyID:          1,
			ProjectID:      rf.ProjectID(),
			KeyEnabled:     s.Key != "disabled",
			ProjectEnabled: true,
			AllowedOrigins: origins,
		}
	}
	return fk
}

func (f *fakeKeys) ResolveKey(_ context.Context, publicKey string) (ingest.KeyInfo, error) {
	ki, ok := f.keys[publicKey]
	if !ok {
		return ingest.KeyInfo{}, ingest.ErrKeyNotFound
	}
	return ki, nil
}

func (f *fakeKeys) ProjectOrigins(_ context.Context, projectID int64) ([]string, bool, error) {
	if projectID != f.projectID {
		return nil, false, nil
	}
	return f.origins, true, nil
}

// unlimitedQuotas is the conformance setup: no rate limits, no daily cap, spike sampling off.
type unlimitedQuotas struct{}

func (unlimitedQuotas) Active(ingest.QuotaSubject, time.Time) []ingest.RateLimit { return nil }

func (unlimitedQuotas) Consume(_ ingest.QuotaSubject, items []ingest.QuotaItem, _ time.Time) []ingest.QuotaDecision {
	out := make([]ingest.QuotaDecision, len(items))
	for i := range out {
		out[i].Allowed = true
	}
	return out
}

func (unlimitedQuotas) Refund(ingest.QuotaSubject, []ingest.QuotaItem, time.Time) {}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }
