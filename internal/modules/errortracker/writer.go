package errortracker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Writer defaults.
const (
	// DefaultBatchSize: per-batch costs (one upsert per distinct issue tag value, issue counters, hourly
	// counts, the commit) do not grow with the batch, so 2000 sustains about 25% more events/s than 1000 on
	// the same disk (docs/performance/P2.md). A batch still waits at most FlushInterval.
	DefaultBatchSize     = 2000
	DefaultFlushInterval = 250 * time.Millisecond // D28: at most 250 ms between accept and write
)

// WriterConfig tunes the batch writer. Zero fields take the defaults.
type WriterConfig struct {
	// BatchSize is the most work units in one batch (one Store transaction).
	BatchSize int
	// FlushInterval is the longest a unit waits in a partial batch (D28: ≤ 250 ms; larger values are
	// clamped to 250 ms).
	FlushInterval time.Duration
	// Processors is the number of goroutines that group and compress events in parallel before the
	// single writer goroutine stores them. Default min(4, GOMAXPROCS).
	Processors int
}

func (c WriterConfig) withDefaults() WriterConfig {
	if c.BatchSize <= 0 {
		c.BatchSize = DefaultBatchSize
	}
	if c.FlushInterval <= 0 || c.FlushInterval > DefaultFlushInterval {
		c.FlushInterval = DefaultFlushInterval
	}
	if c.Processors <= 0 {
		c.Processors = min(4, runtime.GOMAXPROCS(0))
	}
	return c
}

// WriterDeps are the ports the writer uses. Store is required.
type WriterDeps struct {
	Store     Store
	Publisher eventbus.Publisher // domain events after commit; nil = none
	Logger    *slog.Logger       // nil = slog.Default()
	// Hooks for work units that are not events. nil = not persisted yet: counted and logged at debug.
	CheckIns      UnitHandler // check_in (monitors, Phase 9)
	Sessions      UnitHandler // session and sessions (release health, Phase 10)
	ClientReports UnitHandler // client_report (ops usage, task 7.6)
	Duplicates    DuplicateHandler
	// Discards drops events whose grouping hash the project discarded; nil = none.
	Discards HashDiscarder
	// Symbolicator maps minified frames before grouping (sourcemaps); nil = none.
	Symbolicator Symbolicator
}

// WriterStats are counters since start.
type WriterStats struct {
	Batches      int64
	Events       int64 // stored
	Duplicates   int64
	Failed       int64 // events dropped after retries (bug or broken database; logged at error)
	OtherUnits   int64 // non-event units handed to hooks (or not persisted yet)
	DroppedOther int64 // non-event units with no hook
	Discarded    int64 // events dropped because their grouping hash is discarded
}

// Writer is the single batch writer (task 3.7, CLAUDE.md rule 6): processors drain the Queue and
// prepare events (grouping, compression) in parallel; one goroutine collects them into batches of at
// most BatchSize units or FlushInterval and stores each batch with one Store call (one transaction).
type Writer struct {
	q    *Queue
	deps WriterDeps
	cfg  WriterConfig
	log  *slog.Logger

	items    chan item
	ctx      context.Context // cancelled only when Close gives up
	cancel   context.CancelFunc
	procWG   sync.WaitGroup
	done     chan struct{}
	start    sync.Once
	stopOnce sync.Once

	batches, events, dups, failed, other, droppedOther, discarded atomic.Int64
}

type item struct {
	ev   *PreparedEvent
	unit ingest.WorkUnit // non-event unit
}

// NewWriter builds the writer for q. Call Start, and Close on shutdown.
func NewWriter(q *Queue, deps WriterDeps, cfg WriterConfig) *Writer {
	if deps.Store == nil {
		panic("errortracker: NewWriter needs a Store")
	}
	cfg = cfg.withDefaults()
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Writer{q: q, deps: deps, cfg: cfg, log: log.With("component", "batch_writer"),
		items: make(chan item, cfg.BatchSize), ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

// Start launches the processors and the writer goroutine. Calling it twice is a no-op.
func (w *Writer) Start() {
	w.start.Do(func() {
		for range w.cfg.Processors {
			w.procWG.Add(1)
			go w.process()
		}
		go func() {
			w.procWG.Wait()
			close(w.items)
		}()
		go w.run()
	})
}

// Close stops intake (TryEnqueue answers false from now on), drains the queue, writes everything
// still held and waits for the last batch to commit (D28 graceful drain). If ctx ends first, the
// remaining units are abandoned and Close returns an error naming how many were still queued.
// Stop the HTTP server before calling Close, so no request is accepted that cannot be written.
func (w *Writer) Close(ctx context.Context) error {
	w.Start() // a writer that was never started still drains
	w.stopOnce.Do(w.q.close)
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		left := w.q.Len() + len(w.items)
		w.cancel()
		return fmt.Errorf("batch writer: drain stopped with about %d work units unwritten: %w", left, ctx.Err())
	}
}

// Stats returns the counters.
func (w *Writer) Stats() WriterStats {
	return WriterStats{Batches: w.batches.Load(), Events: w.events.Load(), Duplicates: w.dups.Load(),
		Failed: w.failed.Load(), OtherUnits: w.other.Load(), DroppedOther: w.droppedOther.Load(),
		Discarded: w.discarded.Load()}
}

func (w *Writer) process() {
	defer w.procWG.Done()
	for u := range w.q.receive() {
		w.q.done()
		var it item
		if ev, ok := u.(*ingest.EventItem); ok {
			p, err := prepare(ev, w.symbolicate(ev))
			if err != nil {
				w.failed.Add(1)
				w.log.Warn("event dropped: cannot prepare", "project_id", ev.ProjectID, "err", err)
				continue
			}
			if w.deps.Discards != nil && w.deps.Discards.DiscardEvent(w.ctx, p) {
				w.discarded.Add(1)
				continue
			}
			it.ev = p
		} else {
			it.unit = u
		}
		w.items <- it
	}
}

// symbolicate runs the Symbolicator, if any, and reports whether it changed frames. A panic keeps the
// event as sent (Symbolicate only replaces the payload once it is done).
func (w *Writer) symbolicate(ev *ingest.EventItem) (changed bool) {
	if w.deps.Symbolicator == nil {
		return false
	}
	payload, frame := ev.Payload, ev.Record.Frame
	defer func() {
		if r := recover(); r != nil {
			w.log.Error("symbolication panicked; event grouped as sent", "project_id", ev.ProjectID, "panic", r)
			ev.Payload, ev.Record.Frame, changed = payload, frame, false
		}
	}()
	return w.deps.Symbolicator.Symbolicate(w.ctx, ev)
}

type batch struct {
	events []*PreparedEvent
	others map[ingest.ItemType][]ingest.WorkUnit
	n      int
}

func (b *batch) add(it item) {
	b.n++
	if it.ev != nil {
		b.events = append(b.events, it.ev)
		return
	}
	if b.others == nil {
		b.others = map[ingest.ItemType][]ingest.WorkUnit{}
	}
	b.others[it.unit.Type()] = append(b.others[it.unit.Type()], it.unit)
}

func (w *Writer) run() {
	defer close(w.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	var timerC <-chan time.Time
	b := &batch{}
	flush := func() {
		if b.n > 0 {
			w.flush(b)
			b = &batch{}
		}
		if timerC != nil {
			timer.Stop()
			timerC = nil
		}
	}
	for {
		select {
		case it, ok := <-w.items:
			if !ok {
				flush()
				return
			}
			b.add(it)
			if b.n == 1 {
				timer.Reset(w.cfg.FlushInterval)
				timerC = timer.C
			}
			if b.n >= w.cfg.BatchSize {
				flush()
			}
		case <-timerC:
			timerC = nil
			flush()
		}
	}
}

func (w *Writer) flush(b *batch) {
	w.batches.Add(1)
	if len(b.events) > 0 {
		w.writeEvents(b.events)
	}
	for _, typ := range []ingest.ItemType{ingest.ItemCheckIn, ingest.ItemSession, ingest.ItemSessions, ingest.ItemClientReport} {
		units := b.others[typ]
		if len(units) == 0 {
			continue
		}
		w.other.Add(int64(len(units)))
		h := w.hookFor(typ)
		if h == nil {
			w.droppedOther.Add(int64(len(units)))
			w.log.Debug("work units not persisted yet: no handler for this type", "type", string(typ), "count", len(units))
			continue
		}
		if err := h.HandleUnits(w.ctx, units); err != nil {
			w.log.Error("work unit handler failed", "type", string(typ), "count", len(units), "err", err)
		}
	}
	// Types the writer does not know (a future ingest item type) are never silently lost.
	for typ, units := range b.others {
		switch typ {
		case ingest.ItemCheckIn, ingest.ItemSession, ingest.ItemSessions, ingest.ItemClientReport:
		default:
			w.droppedOther.Add(int64(len(units)))
			w.log.Debug("work units of an unknown type not persisted", "type", string(typ), "count", len(units))
		}
	}
}

func (w *Writer) hookFor(t ingest.ItemType) UnitHandler {
	switch t {
	case ingest.ItemCheckIn:
		return w.deps.CheckIns
	case ingest.ItemSession, ingest.ItemSessions:
		return w.deps.Sessions
	case ingest.ItemClientReport:
		return w.deps.ClientReports
	}
	return nil
}

// Retry backoffs for a failing batch before it is split to isolate a bad event.
var retryBackoff = []time.Duration{50 * time.Millisecond, 200 * time.Millisecond}

func (w *Writer) writeEvents(evs []*PreparedEvent) {
	var res WriteResult
	var err error
	for attempt := 0; ; attempt++ {
		res, err = w.deps.Store.WriteEvents(w.ctx, evs)
		if err == nil || w.ctx.Err() != nil || attempt >= len(retryBackoff) {
			break
		}
		w.log.Warn("batch write failed, retrying", "events", len(evs), "attempt", attempt+1, "err", err)
		select {
		case <-time.After(retryBackoff[attempt]):
		case <-w.ctx.Done():
		}
	}
	if err != nil {
		if len(evs) > 1 && w.ctx.Err() == nil {
			// Split to isolate the event that breaks the batch; the rest is still written.
			mid := len(evs) / 2
			w.writeEvents(evs[:mid])
			w.writeEvents(evs[mid:])
			return
		}
		w.failed.Add(int64(len(evs)))
		if w.ctx.Err() != nil || errors.Is(err, context.Canceled) {
			// Close gave up: one line for the whole batch.
			w.log.Warn("events dropped: shutdown drain abandoned", "events", len(evs))
			return
		}
		for _, e := range evs {
			w.log.Error("event dropped: write failed", "project_id", e.ProjectID, "event_id", e.EventIDHex, "err", err)
		}
		return
	}
	w.events.Add(int64(res.Inserted))
	w.dups.Add(int64(len(res.Duplicates)))
	if res.Dropped > 0 {
		w.failed.Add(int64(res.Dropped))
	}
	if len(res.Duplicates) > 0 {
		if w.deps.Duplicates != nil {
			w.deps.Duplicates.HandleDuplicates(w.ctx, res.Duplicates)
		} else {
			w.log.Debug("duplicate events not stored", "count", len(res.Duplicates))
		}
	}
	w.publish(res)
}

func (w *Writer) publish(res WriteResult) {
	if w.deps.Publisher == nil {
		return
	}
	n := len(res.Created) + len(res.Regressed) + len(res.Unsnoozed)
	if n == 0 {
		return
	}
	evs := make([]eventbus.Event, 0, n)
	for _, e := range res.Created {
		evs = append(evs, e)
	}
	for _, e := range res.Regressed {
		evs = append(evs, e)
	}
	for _, e := range res.Unsnoozed {
		evs = append(evs, e)
	}
	if err := w.deps.Publisher.Publish(w.ctx, evs...); err != nil {
		w.log.Warn("domain events not published", "count", n, "err", err)
	}
}
