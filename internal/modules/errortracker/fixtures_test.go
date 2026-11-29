package errortracker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Real SDK payloads: the captured conformance fixtures (read-only) are replayed through the real ingest
// handler, so grouping sees exactly the normalised EventItems the queue receives in production.

const fixturesDir = "../../../test/conformance/fixtures"

type anyKey struct{}

func (anyKey) ResolveKey(context.Context, string) (ingest.KeyInfo, error) {
	return ingest.KeyInfo{KeyID: 1, ProjectID: 1, KeyEnabled: true, ProjectEnabled: true, AllowedOrigins: []string{"*"}}, nil
}
func (anyKey) ProjectOrigins(context.Context, int64) ([]string, bool, error) {
	return []string{"*"}, true, nil
}

type allowAll struct{}

func (allowAll) Active(ingest.QuotaSubject, time.Time) []ingest.RateLimit { return nil }
func (allowAll) Consume(_ ingest.QuotaSubject, items []ingest.QuotaItem, _ time.Time) []ingest.QuotaDecision {
	out := make([]ingest.QuotaDecision, len(items))
	for i := range out {
		out[i].Allowed = true
	}
	return out
}
func (allowAll) Refund(ingest.QuotaSubject, []ingest.QuotaItem, time.Time) {}

type noOutcomes struct{}

func (noOutcomes) RecordOutcomes(context.Context, ingest.OutcomeBatch) {}

type recordQueue struct {
	mu    sync.Mutex
	units []ingest.WorkUnit
}

func (q *recordQueue) TryEnqueue(u []ingest.WorkUnit) bool {
	q.mu.Lock()
	q.units = append(q.units, u...)
	q.mu.Unlock()
	return true
}

type fixtureReq struct {
	Method   string              `json:"method"`
	Path     string              `json:"path"`
	RawQuery string              `json:"raw_query"`
	Headers  map[string][]string `json:"headers"`
}

// fixtureUnits replays every request of a fixture and returns the work units ingest enqueued.
func fixtureUnits(t *testing.T, name string) []ingest.WorkUnit {
	t.Helper()
	dir := filepath.Join(fixturesDir, name)
	files, _ := filepath.Glob(filepath.Join(dir, "request*.json"))
	if len(files) == 0 {
		t.Skipf("fixture %s not available", name)
	}
	sort.Strings(files)
	q := &recordQueue{}
	h := ingest.NewHandler(ingest.Deps{Keys: anyKey{}, Queue: q, Quotas: allowAll{}, Outcomes: noOutcomes{},
		Clock: clock.NewFake(time.Date(2026, 11, 29, 7, 25, 0, 0, time.UTC)), Logger: slog.New(slog.DiscardHandler)},
		ingest.DefaultOptions())
	mux := http.NewServeMux()
	ingest.Mount(mux, h, "")
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var fr fixtureReq
		if err := json.Unmarshal(raw, &fr); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if fr.Method != http.MethodPost {
			continue
		}
		body, _ := os.ReadFile(filepath.Join(dir, strings.Replace(strings.TrimSuffix(filepath.Base(f), ".json")+".bin", "request", "body", 1)))
		target := fr.Path
		if fr.RawQuery != "" {
			target += "?" + fr.RawQuery
		}
		r := httptest.NewRequest(fr.Method, target, bytes.NewReader(body))
		for k, vs := range fr.Headers {
			if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
				continue
			}
			for _, v := range vs {
				r.Header.Add(k, v)
			}
		}
		r.RemoteAddr = "198.51.100.9:40000"
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK && w.Code != http.StatusUnsupportedMediaType { // br without decoder: 415
			t.Fatalf("%s: status %d %s", f, w.Code, w.Body.String())
		}
	}
	return q.units
}

// fixtureEvents returns the event items of a fixture (at least one).
func fixtureEvents(t *testing.T, name string) []*ingest.EventItem {
	t.Helper()
	var out []*ingest.EventItem
	for _, u := range fixtureUnits(t, name) {
		if e, ok := u.(*ingest.EventItem); ok {
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		t.Fatalf("fixture %s: no event items", name)
	}
	return out
}
