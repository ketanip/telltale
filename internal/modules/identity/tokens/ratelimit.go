package tokens

import (
	"math"
	"sync"
	"time"
)

// limiter is a per-token token bucket held in memory: capacity = the token's limit per minute, refilled
// continuously at limit/minute. A restart refills every bucket, which is acceptable for a per-minute
// limit.
type limiter struct {
	mu      sync.Mutex
	buckets map[int64]*bucket
	sweep   time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	limit  int
}

func newLimiter() *limiter { return &limiter{buckets: map[int64]*bucket{}} }

// allow takes one request from the token's bucket. When empty it returns false and how long until one
// request is available.
func (l *limiter) allow(id int64, limit int, now time.Time) (bool, time.Duration) {
	if limit <= 0 {
		return false, time.Minute
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gc(now)
	b := l.buckets[id]
	if b == nil || b.limit != limit {
		b = &bucket{tokens: float64(limit), last: now, limit: limit}
		l.buckets[id] = b
	}
	rate := float64(limit) / float64(time.Minute) // per nanosecond
	if el := now.Sub(b.last); el > 0 {
		b.tokens = math.Min(float64(limit), b.tokens+float64(el)*rate)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration(math.Ceil((1 - b.tokens) / rate))
	return false, wait
}

// gc drops buckets idle for over two minutes (they would be full again anyway), at most once a minute.
func (l *limiter) gc(now time.Time) {
	if now.Sub(l.sweep) < time.Minute {
		return
	}
	l.sweep = now
	for id, b := range l.buckets {
		if now.Sub(b.last) > 2*time.Minute {
			delete(l.buckets, id)
		}
	}
}

func (l *limiter) forget(id int64) {
	l.mu.Lock()
	delete(l.buckets, id)
	l.mu.Unlock()
}
