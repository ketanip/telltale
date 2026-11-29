package ops

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/db"
)

// Recorder defaults.
const (
	DefaultFlushInterval = 10 * time.Second
	DefaultQueueSize     = 4096 // batches (one per envelope)
)

// RecorderOptions tune the OutcomeRecorder; zero values use the defaults.
type RecorderOptions struct {
	FlushInterval time.Duration
	QueueSize     int
	Logger        *slog.Logger
}

type outcomeKey struct {
	project, bucket, key int64
	category, outcome    string
	reason               string
}

// OutcomeRecorder implements ingest.OutcomeRecorder. RecordOutcomes only does a non-blocking send on a
// bounded channel; one goroutine aggregates per (project, hour, key, category, outcome, reason) and
// flushes with a single db.Write every FlushInterval and on Close.
type OutcomeRecorder struct {
	db   *db.DB
	opts RecorderOptions
	log  *slog.Logger

	mu     sync.RWMutex // guards closed vs. sends on ch
	closed bool
	ch     chan ingest.OutcomeBatch
	done   chan struct{}
	flush  chan chan struct{} // test/ops hook: flush now

	dropped      atomic.Int64 // batches dropped because the queue was full (or after Close)
	flushErrors  atomic.Int64
	lostOutcomes atomic.Int64 // quantity lost to flush errors
}

var _ ingest.OutcomeRecorder = (*OutcomeRecorder)(nil)

// NewOutcomeRecorder starts the aggregation goroutine. Call Close at shutdown.
func NewOutcomeRecorder(d *db.DB, o RecorderOptions) *OutcomeRecorder {
	if o.FlushInterval <= 0 {
		o.FlushInterval = DefaultFlushInterval
	}
	if o.QueueSize <= 0 {
		o.QueueSize = DefaultQueueSize
	}
	lg := o.Logger
	if lg == nil {
		lg = slog.Default()
	}
	r := &OutcomeRecorder{db: d, opts: o, log: lg,
		ch: make(chan ingest.OutcomeBatch, o.QueueSize), done: make(chan struct{}), flush: make(chan chan struct{})}
	go r.run()
	return r
}

// RecordOutcomes never blocks: when the queue is full the batch is counted in Dropped and a warning is
// logged (rate-limited to one per second).
func (r *OutcomeRecorder) RecordOutcomes(_ context.Context, b ingest.OutcomeBatch) {
	if len(b.Outcomes) == 0 {
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.closed {
		select {
		case r.ch <- b:
			return
		default:
		}
	}
	if n := r.dropped.Add(1); n == 1 || n%1000 == 0 {
		r.log.Warn("ops: outcome recording dropped (queue full or closed)", "dropped_batches_total", n)
	}
}

// Dropped is the number of batches dropped so far (the dropped-recording metric).
func (r *OutcomeRecorder) Dropped() int64 { return r.dropped.Load() }

// FlushErrors is the number of failed flush transactions.
func (r *OutcomeRecorder) FlushErrors() int64 { return r.flushErrors.Load() }

// Flush forces a flush of everything queued so far and waits for it (tests, shutdown hooks).
func (r *OutcomeRecorder) Flush(ctx context.Context) error {
	ack := make(chan struct{})
	select {
	case r.flush <- ack:
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-ack:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close stops accepting batches, drains the queue and does a final flush, bounded by ctx. It is
// idempotent.
func (r *OutcomeRecorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.ch)
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *OutcomeRecorder) run() {
	defer close(r.done)
	agg := map[outcomeKey]int64{}
	t := time.NewTicker(r.opts.FlushInterval)
	defer t.Stop()
	drain := func() { // take what is already queued without blocking
		for {
			select {
			case b, ok := <-r.ch:
				if !ok {
					return
				}
				add(agg, b)
			default:
				return
			}
		}
	}
	for {
		select {
		case b, ok := <-r.ch:
			if !ok {
				r.flushAgg(agg)
				return
			}
			add(agg, b)
		case <-t.C:
			drain()
			agg = r.flushAgg(agg)
		case ack := <-r.flush:
			drain()
			agg = r.flushAgg(agg)
			close(ack)
		}
	}
}

func add(agg map[outcomeKey]int64, b ingest.OutcomeBatch) {
	bucket := b.Received.UTC().Truncate(time.Hour).UnixMilli()
	for _, o := range b.Outcomes {
		if !validOutcome(o.Kind) {
			continue
		}
		cat := string(o.Category)
		if cat == "" {
			cat = string(ingest.CategoryDefault)
		}
		agg[outcomeKey{b.ProjectID, bucket, b.KeyID, trunc(cat, 64), string(o.Kind), trunc(o.Reason, 64)}]++
	}
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func validOutcome(k ingest.OutcomeKind) bool {
	switch k {
	case ingest.OutcomeKept, ingest.OutcomeDropped, ingest.OutcomeFiltered, ingest.OutcomeRateLimited,
		ingest.OutcomeSampled, ingest.OutcomeInvalid, ingest.OutcomeTooLarge:
		return true
	}
	return false
}

// flushAgg writes agg in one db.Write and returns the map to keep aggregating into (empty on success).
// If the transaction fails (for example a foreign key on a project deleted meanwhile), the rows are retried
// one by one so that one bad row cannot lose the others; rows that still fail are counted as lost.
func (r *OutcomeRecorder) flushAgg(agg map[outcomeKey]int64) map[outcomeKey]int64 {
	if len(agg) == 0 {
		return agg
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for k, q := range agg {
			if err := upsert(ctx, tx, k, q); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.flushErrors.Add(1)
		r.log.Warn("ops: outcome flush failed, retrying rows individually", "error", err, "rows", len(agg))
		for k, q := range agg {
			if err := r.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error { return upsert(ctx, tx, k, q) }); err != nil {
				r.lostOutcomes.Add(q)
				if !strings.Contains(err.Error(), "FOREIGN KEY") {
					r.log.Warn("ops: outcome row lost", "error", err, "project_id", k.project, "quantity", q)
				}
			}
		}
	}
	return map[outcomeKey]int64{}
}

func upsert(ctx context.Context, tx bun.Tx, k outcomeKey, q int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ingest_outcomes (project_id, bucket_start, key_id, category, outcome, reason, quantity)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, bucket_start, key_id, category, outcome, reason)
		DO UPDATE SET quantity = quantity + excluded.quantity`,
		k.project, k.bucket, k.key, k.category, k.outcome, k.reason, q)
	return err
}
