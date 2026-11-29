package errortracker

import (
	"sync"
	"sync/atomic"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// DefaultQueueSize is the ingest spec's default capacity (section 10, `ingest.queue_size`).
const DefaultQueueSize = 10000

// Queue is the single bounded in-memory ingest queue (ingest spec section 10). It implements
// ingest.Queue: TryEnqueue takes all units of an envelope or none, never blocks, and is bounded by the
// number of work units. The batch writer's processors drain it.
type Queue struct {
	ch       chan ingest.WorkUnit
	capacity int64
	used     atomic.Int64 // units reserved: in the channel or about to be sent

	mu     sync.RWMutex // TryEnqueue holds R while sending; close takes W
	closed bool
}

var _ ingest.Queue = (*Queue)(nil)

// NewQueue returns a queue holding at most capacity work units (DefaultQueueSize when ≤ 0).
func NewQueue(capacity int) *Queue {
	if capacity <= 0 {
		capacity = DefaultQueueSize
	}
	return &Queue{ch: make(chan ingest.WorkUnit, capacity), capacity: int64(capacity)}
}

// TryEnqueue implements ingest.Queue. It returns false when the queue is closed (draining), when the
// units would not all fit, or when units is longer than the capacity.
func (q *Queue) TryEnqueue(units []ingest.WorkUnit) bool {
	n := int64(len(units))
	if n == 0 {
		return true
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.closed {
		return false
	}
	for {
		used := q.used.Load()
		if used+n > q.capacity {
			return false
		}
		if q.used.CompareAndSwap(used, used+n) {
			break
		}
	}
	// The reservation guarantees room in the channel: these sends never block.
	for _, u := range units {
		q.ch <- u
	}
	return true
}

// Len is the number of units waiting.
func (q *Queue) Len() int { return int(q.used.Load()) }

// Cap is the capacity in work units.
func (q *Queue) Cap() int { return int(q.capacity) }

// receive returns the channel consumers read from; each unit read must be followed by done().
func (q *Queue) receive() <-chan ingest.WorkUnit { return q.ch }

func (q *Queue) done() { q.used.Add(-1) }

// close stops intake; consumers drain what is left, then see the channel closed.
func (q *Queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.closed = true
		close(q.ch)
	}
}
