package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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

	"github.com/ketanip/telltale/internal/platform/clock"
)

// Test doubles and helpers shared by the handler tests.

const (
	testKey     = "0123456789abcdef0123456789abcdef"
	testProject = int64(1)
)

type fakeKeys struct {
	mu      sync.Mutex
	keys    map[string]KeyInfo
	origins map[int64][]string
}

func newFakeKeys() *fakeKeys {
	return &fakeKeys{keys: map[string]KeyInfo{}, origins: map[int64][]string{}}
}

func (f *fakeKeys) add(key string, info KeyInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[key] = info
	f.origins[info.ProjectID] = info.AllowedOrigins
}

func (f *fakeKeys) ResolveKey(_ context.Context, k string) (KeyInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, ok := f.keys[k]
	if !ok {
		return KeyInfo{}, ErrKeyNotFound
	}
	return info, nil
}

func (f *fakeKeys) ProjectOrigins(_ context.Context, id int64) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.origins[id]
	return o, ok, nil
}

type fakeQueue struct {
	mu      sync.Mutex
	full    bool
	batches [][]WorkUnit
}

func (q *fakeQueue) TryEnqueue(u []WorkUnit) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.full {
		return false
	}
	q.batches = append(q.batches, u)
	return true
}

func (q *fakeQueue) last() []WorkUnit {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.batches) == 0 {
		return nil
	}
	return q.batches[len(q.batches)-1]
}

func (q *fakeQueue) reset() {
	q.mu.Lock()
	q.batches = nil
	q.mu.Unlock()
}

type fakeOutcomes struct {
	mu      sync.Mutex
	batches []OutcomeBatch
}

func (o *fakeOutcomes) RecordOutcomes(_ context.Context, b OutcomeBatch) {
	o.mu.Lock()
	o.batches = append(o.batches, b)
	o.mu.Unlock()
}

func (o *fakeOutcomes) last() *OutcomeBatch {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.batches) == 0 {
		return nil
	}
	b := o.batches[len(o.batches)-1]
	return &b
}

func (o *fakeOutcomes) reset() {
	o.mu.Lock()
	o.batches = nil
	o.mu.Unlock()
}

// unlimited is a Quotas that allows everything (the conformance default).
type unlimited struct{}

func (unlimited) Active(QuotaSubject, time.Time) []RateLimit { return nil }
func (unlimited) Consume(_ QuotaSubject, items []QuotaItem, _ time.Time) []QuotaDecision {
	out := make([]QuotaDecision, len(items))
	for i := range out {
		out[i].Allowed = true
	}
	return out
}
func (unlimited) Refund(QuotaSubject, []QuotaItem, time.Time) {}

type env struct {
	t        *testing.T
	keys     *fakeKeys
	queue    *fakeQueue
	outcomes *fakeOutcomes
	clock    *clock.Fake
	h        http.Handler
	deps     Deps
	opts     Options
}

var testNow = time.Date(2026, 11, 29, 7, 25, 0, 0, time.UTC)

func newEnv(t *testing.T, mods ...func(*Deps, *Options)) *env {
	t.Helper()
	e := &env{t: t, keys: newFakeKeys(), queue: &fakeQueue{}, outcomes: &fakeOutcomes{}, clock: clock.NewFake(testNow)}
	e.keys.add(testKey, KeyInfo{KeyID: 11, ProjectID: testProject, KeyEnabled: true, ProjectEnabled: true, AllowedOrigins: []string{"*"}})
	e.deps = Deps{Keys: e.keys, Queue: e.queue, Quotas: unlimited{}, Outcomes: e.outcomes, Clock: e.clock, Logger: slog.New(slog.DiscardHandler)}
	e.opts = DefaultOptions()
	for _, m := range mods {
		m(&e.deps, &e.opts)
	}
	e.h = NewHandler(e.deps, e.opts)
	return e
}

// do sends a request through a real mux, as wire.go would mount it.
func (e *env) do(r *http.Request) *httptest.ResponseRecorder {
	e.t.Helper()
	mux := http.NewServeMux()
	Mount(mux, e.h, e.opts.PathPrefix)
	if r.RemoteAddr == "" || r.RemoteAddr == "192.0.2.1:1234" {
		r.RemoteAddr = "198.51.100.9:40000"
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func (e *env) post(path string, hdr map[string]string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return e.do(r)
}

func authHdr() map[string]string {
	return map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + testKey + ", sentry_version=7"}
}

func envelope(header string, items ...string) []byte {
	var b strings.Builder
	b.WriteString(header)
	for _, it := range items {
		b.WriteString("\n")
		b.WriteString(it)
	}
	b.WriteString("\n")
	return []byte(b.String())
}

// ---------------------------------------------------------------------------------------------------------
// Fixtures (read-only, test/conformance/fixtures)
// ---------------------------------------------------------------------------------------------------------

const fixturesDir = "../../../test/conformance/fixtures"

type fixtureRequest struct {
	File     string
	Method   string              `json:"method"`
	Path     string              `json:"path"`
	RawQuery string              `json:"raw_query"`
	Headers  map[string][]string `json:"headers"`
	Body     []byte              `json:"-"`
}

func loadFixture(t *testing.T, name string) []fixtureRequest {
	t.Helper()
	dir := filepath.Join(fixturesDir, name)
	files, err := filepath.Glob(filepath.Join(dir, "request*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("fixture %s: no request files", name)
	}
	num := func(f string) int {
		base := strings.TrimSuffix(filepath.Base(f), ".json")
		if base == "request" {
			return 1
		}
		n := 0
		for _, c := range strings.TrimPrefix(base, "request-") {
			n = n*10 + int(c-'0')
		}
		return n
	}
	sort.Slice(files, func(i, j int) bool { return num(files[i]) < num(files[j]) })
	var out []fixtureRequest
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var fr fixtureRequest
		if err := json.Unmarshal(b, &fr); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		fr.File = filepath.Base(f)
		bodyName := strings.Replace(strings.TrimSuffix(fr.File, ".json")+".bin", "request", "body", 1)
		fr.Body, _ = os.ReadFile(filepath.Join(dir, bodyName))
		out = append(out, fr)
	}
	return out
}

// fixtureKey returns the public key a fixture authenticates with.
func fixtureKey(reqs []fixtureRequest) string {
	for _, r := range reqs {
		for _, v := range r.Headers["X-Sentry-Auth"] {
			if p, ok := parseSentryAuth(v); ok && p["sentry_key"] != "" {
				return p["sentry_key"]
			}
		}
		if q := lenientQuery(r.RawQuery); q.Get("sentry_key") != "" {
			return q.Get("sentry_key")
		}
	}
	return ""
}

func (e *env) replay(fr fixtureRequest) *httptest.ResponseRecorder {
	e.t.Helper()
	target := fr.Path
	if fr.RawQuery != "" {
		target += "?" + fr.RawQuery
	}
	r := httptest.NewRequest(fr.Method, target, bytes.NewReader(fr.Body))
	for k, vs := range fr.Headers {
		if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	if fr.Headers["Content-Length"] == nil {
		r.ContentLength = -1 // chunked, as @sentry/node sends it
	} else {
		r.ContentLength = int64(len(fr.Body))
	}
	return e.do(r)
}

func readAllString(r io.Reader) string {
	b, _ := io.ReadAll(r)
	return string(b)
}
