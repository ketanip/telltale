package conformance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

type fakeProjects struct{ last ProjectSetup }

func (f *fakeProjects) ResetFixedProject(_ context.Context, s ProjectSetup) error {
	f.last = s
	return nil
}

type nopScrubber struct{ ip string }

func (nopScrubber) Scrub(context.Context, ingest.ScrubInput) {}

type sink struct{ batches int }

func (s *sink) TryEnqueue([]ingest.WorkUnit) bool                   { return true }
func (s *sink) RecordOutcomes(context.Context, ingest.OutcomeBatch) { s.batches++ }

func TestCaptureAndObservations(t *testing.T) {
	var processed atomic.Int64
	fp := &fakeProjects{}
	s, err := New(Deps{Projects: fp, Processed: processed.Load,
		NewScrubber: func(ip string) (ingest.Scrubber, error) { return nopScrubber{ip}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	down := &sink{}
	q, rec := s.Queue(down), s.Outcomes(down)
	ingestH := s.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := &ingest.EventItem{Record: ingest.EventRecord{EventID: "abc", Level: "error"}}
		q.TryEnqueue([]ingest.WorkUnit{u})
		rec.RecordOutcomes(r.Context(), ingest.OutcomeBatch{Status: 200, Outcomes: []ingest.Outcome{
			{ItemIndex: 0, ItemType: "event", Kind: ingest.OutcomeKept}}})
	}))
	mux := http.NewServeMux()
	s.Mount(mux, "")
	mux.Handle("/api/1/envelope/", ingestH)

	do := func(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := do("POST", "/__conformance/setup", `{"project_id":1,"public_keys":["AB"],"key":"disabled","ip":"drop"}`, nil); w.Code != 200 {
		t.Fatalf("setup = %d %s", w.Code, w.Body)
	}
	if fp.last.ID != 1 || fp.last.KeyState != KeyDisabled || fp.last.PublicKeys[0] != "ab" || fp.last.AllowedOrigins[0] != "*" {
		t.Fatalf("setup passed %+v", fp.last)
	}
	if w := do("POST", "/__conformance/setup", `{"project_id":1,"nope":1}`, nil); w.Code != 400 {
		t.Fatalf("unknown field = %d", w.Code)
	}

	do("POST", "/api/1/envelope/", "", map[string]string{SeqHeader: "3"})
	do("POST", "/api/1/envelope/", "", nil) // untagged: passes through, not recorded
	if down.batches != 2 {
		t.Fatalf("downstream saw %d batches, want 2", down.batches)
	}
	processed.Store(2) // the writer finished both units
	w := do("GET", "/__conformance/observations/3", "", nil)
	var obs observationJSON
	if err := json.Unmarshal(w.Body.Bytes(), &obs); err != nil || w.Code != 200 {
		t.Fatalf("observations = %d %s", w.Code, w.Body)
	}
	if !obs.OutcomesRecorded || len(obs.Outcomes) != 1 || obs.Outcomes[0].Kind != "kept" ||
		len(obs.Records["events"]) != 1 || obs.Records["events"][0]["event_id"] != "abc" {
		t.Fatalf("observation = %+v", obs)
	}
	if w := do("GET", "/__conformance/observations/4", "", nil); w.Code != 404 {
		t.Fatalf("unknown seq = %d", w.Code)
	}
}
