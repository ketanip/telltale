// Package conformance is the test-only side of the live SDK conformance suite (test/conformance, README
// "Live mode"). It exists only when telltale.yml says `conformance: {enabled: true}` (config refuses that
// unless server.listen is loopback); wire.go builds it then and never otherwise.
//
// It provides:
//
//   - POST /__conformance/setup: creates or resets the project with the fixture's id and DSN keys
//     (Projects port), sets privacy.scrubbing.ip for the run (the fixed conformance scrubbing set,
//     EXPECT_FORMAT.md 2.1) and forgets recorded observations.
//   - GET /__conformance/observations/{seq}: for the ingest request that carried
//     X-Telltale-Conformance-Seq: <seq>, its OutcomeBatch and the Records() of the work units it enqueued,
//     read once the batch writer has finished with them.
//
// Capture is done by decorators around ingest's ports (Queue, OutcomeRecorder, Scrubber) and a middleware
// around the ingest handler; none of them changes what ingest does. Tagged requests are served one at a
// time, so the units a request enqueues can be attributed to it (Queue.TryEnqueue has no context).
package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// SeqHeader tags an ingest request with the suite's sequence number.
const SeqHeader = "X-Telltale-Conformance-Seq"

// Limits.
const (
	maxObservations = 4096             // observations kept; older ones are forgotten
	flushWait       = 15 * time.Second // how long GET observations waits for the batch writer
	maxSetupBody    = 64 << 10
)

// Key states of POST /__conformance/setup (EXPECT_FORMAT.md 3.1 setup.key).
const (
	KeyActive   = "active"
	KeyDisabled = "disabled"
	KeyUnknown  = "unknown"
)

// ProjectSetup is the project state a fixture asks for.
type ProjectSetup struct {
	ID             int64
	AllowedOrigins []string
	PublicKeys     []string // lowercase 32 hex
	KeyState       string   // KeyActive, KeyDisabled or KeyUnknown (no key resolves)
}

// Projects creates or resets a project with a fixed id and fixed DSN keys (no inbound filters, no daily
// cap, spike sampling off, no per-key rate limits) and makes the change visible to ingest at once.
type Projects interface {
	ResetFixedProject(ctx context.Context, s ProjectSetup) error
}

// Deps are the ports the conformance endpoints need. All are required.
type Deps struct {
	Projects Projects
	// NewScrubber builds the ingest scrubber for privacy.scrubbing.ip = ip (keep, anonymize or drop).
	NewScrubber func(ip string) (ingest.Scrubber, error)
	// Processed is the number of work units the batch writer has finished with (stored, duplicate,
	// discarded, failed or handed to a unit handler) since start.
	Processed func() int64
	Logger    *slog.Logger
}

// Service records observations and serves the two endpoints.
type Service struct {
	deps Deps
	log  *slog.Logger

	serial   sync.Mutex   // one tagged ingest request at a time
	current  atomic.Int64 // seq of the tagged request being served; 0 = none
	enqueued atomic.Int64 // units accepted by the queue since start (every TryEnqueue goes through Queue)
	scrubber atomic.Pointer[scrubberBox]

	mu  sync.Mutex
	obs map[int64]*observation
}

type scrubberBox struct{ s ingest.Scrubber }

type observation struct {
	batch  *ingest.OutcomeBatch
	units  []ingest.WorkUnit
	target int64 // enqueued count after this request's units; written once Processed reaches it
}

// New builds the service with the default setup (ip keep).
func New(d Deps) (*Service, error) {
	if d.Projects == nil || d.NewScrubber == nil || d.Processed == nil {
		return nil, errors.New("conformance: Projects, NewScrubber and Processed are required")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	s := &Service{deps: d, log: d.Logger.With("component", "conformance"), obs: map[int64]*observation{}}
	sc, err := d.NewScrubber("keep")
	if err != nil {
		return nil, err
	}
	s.scrubber.Store(&scrubberBox{sc})
	return s, nil
}

// ---- capture -------------------------------------------------------------------------------------------

type seqKey struct{}

// Wrap returns the ingest handler with capture: a request carrying SeqHeader is served alone and its
// outcomes and enqueued units are recorded under its seq. Other requests pass through untouched.
func (s *Service) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.Header.Get(SeqHeader)
		if raw == "" {
			next.ServeHTTP(w, r)
			return
		}
		seq, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || seq <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		s.serial.Lock()
		defer s.serial.Unlock()
		s.mu.Lock()
		if len(s.obs) >= maxObservations {
			s.obs = map[int64]*observation{}
		}
		s.obs[seq] = &observation{target: s.enqueued.Load()}
		s.mu.Unlock()
		s.current.Store(seq)
		defer s.current.Store(0)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), seqKey{}, seq)))
	})
}

// Queue decorates the ingest queue: it counts accepted units and records those of the tagged request.
func (s *Service) Queue(q ingest.Queue) ingest.Queue { return &queue{s: s, q: q} }

type queue struct {
	s *Service
	q ingest.Queue
}

func (q *queue) TryEnqueue(units []ingest.WorkUnit) bool {
	if !q.q.TryEnqueue(units) {
		return false
	}
	n := q.s.enqueued.Add(int64(len(units)))
	if seq := q.s.current.Load(); seq != 0 {
		q.s.mu.Lock()
		if o := q.s.obs[seq]; o != nil {
			o.units = append(o.units, units...)
			o.target = n
		}
		q.s.mu.Unlock()
	}
	return true
}

// Outcomes decorates the outcome recorder: the tagged request's batch is recorded, then passed on.
func (s *Service) Outcomes(r ingest.OutcomeRecorder) ingest.OutcomeRecorder {
	return &outcomes{s: s, r: r}
}

type outcomes struct {
	s *Service
	r ingest.OutcomeRecorder
}

func (o *outcomes) RecordOutcomes(ctx context.Context, b ingest.OutcomeBatch) {
	if seq, ok := ctx.Value(seqKey{}).(int64); ok {
		cp := b
		cp.Outcomes = append([]ingest.Outcome(nil), b.Outcomes...)
		o.s.mu.Lock()
		if obs := o.s.obs[seq]; obs != nil && obs.batch == nil {
			obs.batch = &cp
		}
		o.s.mu.Unlock()
	}
	o.r.RecordOutcomes(ctx, b)
}

// Scrubber is the ingest scrubber; setup swaps the one it delegates to.
func (s *Service) Scrubber() ingest.Scrubber { return scrubber{s} }

type scrubber struct{ s *Service }

func (x scrubber) Scrub(ctx context.Context, in ingest.ScrubInput) {
	x.s.scrubber.Load().s.Scrub(ctx, in)
}

// ---- endpoints -----------------------------------------------------------------------------------------

// Mount registers the two endpoints under the path prefix.
func (s *Service) Mount(mux *http.ServeMux, pathPrefix string) {
	p := strings.TrimRight(pathPrefix, "/")
	mux.HandleFunc("POST "+p+"/__conformance/setup", s.setup)
	mux.HandleFunc("GET "+p+"/__conformance/observations/{seq}", s.observations)
}

type setupRequest struct {
	ProjectID      int64    `json:"project_id"`
	PublicKeys     []string `json:"public_keys"`
	Key            string   `json:"key"`
	AllowedOrigins []string `json:"allowed_origins"`
	IP             string   `json:"ip"`
}

func (s *Service) setup(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSetupBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "setup body: "+err.Error())
		return
	}
	if req.Key == "" {
		req.Key = KeyActive
	}
	if req.IP == "" {
		req.IP = "keep"
	}
	switch {
	case req.ProjectID <= 0:
		writeError(w, http.StatusBadRequest, "project_id must be positive")
		return
	case req.Key != KeyActive && req.Key != KeyDisabled && req.Key != KeyUnknown:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("key %q: want active, disabled or unknown", req.Key))
		return
	}
	keys := make([]string, len(req.PublicKeys))
	for i, k := range req.PublicKeys {
		keys[i] = strings.ToLower(k)
	}
	sc, err := s.deps.NewScrubber(req.IP)
	if err != nil {
		writeError(w, http.StatusBadRequest, "ip: "+err.Error())
		return
	}
	origins := req.AllowedOrigins
	if origins == nil {
		origins = []string{"*"}
	}
	if err := s.deps.Projects.ResetFixedProject(r.Context(), ProjectSetup{ID: req.ProjectID, AllowedOrigins: origins,
		PublicKeys: keys, KeyState: req.Key}); err != nil {
		writeError(w, http.StatusBadRequest, "project: "+err.Error())
		return
	}
	s.scrubber.Store(&scrubberBox{sc})
	s.mu.Lock()
	s.obs = map[int64]*observation{}
	s.mu.Unlock()
	s.log.Info("conformance setup", "project_id", req.ProjectID, "keys", len(keys), "key", req.Key, "ip", req.IP)
	writeJSON(w, http.StatusOK, map[string]any{})
}

type outcomeJSON struct {
	ItemIndex int    `json:"item_index"`
	ItemType  string `json:"item_type"`
	Kind      string `json:"kind"`
	Reason    string `json:"reason"`
}

type observationJSON struct {
	OutcomesRecorded bool                        `json:"outcomes_recorded"`
	Outcomes         []outcomeJSON               `json:"outcomes"`
	Records          map[string][]map[string]any `json:"records"`
}

// recordList maps a work unit type to its record list (EXPECT_FORMAT.md 3.5).
var recordList = map[ingest.ItemType]string{
	ingest.ItemEvent:        "events",
	ingest.ItemCheckIn:      "check_ins",
	ingest.ItemSession:      "sessions",
	ingest.ItemSessions:     "session_aggregates",
	ingest.ItemClientReport: "client_reports",
}

func (s *Service) observations(w http.ResponseWriter, r *http.Request) {
	seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	if err != nil || seq <= 0 {
		writeError(w, http.StatusBadRequest, "seq must be a positive integer")
		return
	}
	s.mu.Lock()
	o := s.obs[seq]
	var target int64
	if o != nil {
		target = o.target
	}
	s.mu.Unlock()
	if o == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no ingest request with %s: %d since the last setup", SeqHeader, seq))
		return
	}
	// Wait until the batch writer has finished with this request's units (records are read after
	// processing, e.g. symbolication, and without racing the writer).
	ctx, cancel := context.WithTimeout(r.Context(), flushWait)
	defer cancel()
	for s.deps.Processed() < target {
		select {
		case <-ctx.Done():
			writeError(w, http.StatusGatewayTimeout, fmt.Sprintf("batch writer did not finish seq %d within %s", seq, flushWait))
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	s.mu.Lock()
	out := observationJSON{Outcomes: []outcomeJSON{}, Records: map[string][]map[string]any{}}
	if o.batch != nil {
		out.OutcomesRecorded = true
		for _, x := range o.batch.Outcomes {
			out.Outcomes = append(out.Outcomes, outcomeJSON{ItemIndex: x.ItemIndex, ItemType: x.ItemType,
				Kind: string(x.Kind), Reason: x.Reason})
		}
	}
	units := append([]ingest.WorkUnit(nil), o.units...)
	s.mu.Unlock()
	for _, u := range units {
		list := recordList[u.Type()]
		if list == "" {
			continue
		}
		out.Records[list] = append(out.Records[list], u.Records()...)
	}
	writeJSON(w, http.StatusOK, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}
