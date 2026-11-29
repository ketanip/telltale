// Package memquota is the in-memory Quotas adapter of the ingest module (spec 8.3). It registers itself as
// "memory" in ingest.QuotaDrivers. State lives in process memory only: a restart resets every counter,
// which is acceptable for v1 (one process; the limits protect the box, not a billing contract).
//
// Windows are fixed and aligned to the clock passed in (the key limit window, UTC days for the daily cap,
// minutes for check-ins, sessions and spike detection). All methods are safe for concurrent use.
package memquota

import (
	"math"
	"sync"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

func init() {
	ingest.QuotaDrivers.Register("memory", func(cfg ingest.QuotaConfig) (ingest.Quotas, error) {
		return New(cfg), nil
	})
}

// window is a counter for one fixed window.
type window struct {
	start time.Time
	n     int64
}

// at returns the count for the window starting at start, resetting an older window.
func (w *window) at(start time.Time) *window {
	if !w.start.Equal(start) {
		w.start, w.n = start, 0
	}
	return w
}

type slugKey struct {
	key  int64
	slug string
}

const spikeHistory = 60 // minutes of history for the spike baseline

// spike tracks errors offered per minute for one project.
type spike struct {
	minutes [spikeHistory]int64 // minute index (unix minutes) per slot
	counts  [spikeHistory]int64
}

func (s *spike) add(minute int64) int64 {
	i := int(minute % spikeHistory)
	if s.minutes[i] != minute {
		s.minutes[i], s.counts[i] = minute, 0
	}
	s.counts[i]++
	return s.counts[i]
}

// baseline is the average per minute over the previous minutes that have data (0 when none).
func (s *spike) baseline(minute int64) float64 {
	var sum, n int64
	for i := range s.minutes {
		m := s.minutes[i]
		if m < minute && m >= minute-spikeHistory && m > 0 {
			sum += s.counts[i]
			n++
		}
	}
	if n == 0 {
		return 0
	}
	// Minutes without traffic count as zero: divide by the span the history covers.
	return float64(sum) / float64(spikeHistory)
}

// Store is the in-memory adapter.
type Store struct {
	cfg ingest.QuotaConfig

	mu       sync.Mutex
	keyWin   map[int64]*window   // per key: key rate limit window
	daily    map[int64]*window   // per project: UTC day
	sessions map[int64]*window   // per project: minute
	checkins map[slugKey]*window // per key and monitor slug: minute
	spikes   map[int64]*spike    // per project
	calls    int
}

// New returns an empty store. Zero config fields take ingest.DefaultQuotaConfig values.
func New(cfg ingest.QuotaConfig) *Store {
	d := ingest.DefaultQuotaConfig()
	if cfg.CheckInsPerMinute <= 0 {
		cfg.CheckInsPerMinute = d.CheckInsPerMinute
	}
	if cfg.SessionsPerMinute <= 0 {
		cfg.SessionsPerMinute = d.SessionsPerMinute
	}
	if cfg.SpikeMinPerMinute <= 0 {
		cfg.SpikeMinPerMinute = d.SpikeMinPerMinute
	}
	if cfg.SpikeMultiplier <= 0 {
		cfg.SpikeMultiplier = d.SpikeMultiplier
	}
	return &Store{
		cfg:      cfg,
		keyWin:   map[int64]*window{},
		daily:    map[int64]*window{},
		sessions: map[int64]*window{},
		checkins: map[slugKey]*window{},
		spikes:   map[int64]*spike{},
	}
}

func get[K comparable](m map[K]*window, k K) *window {
	w, ok := m[k]
	if !ok {
		w = &window{}
		m[k] = w
	}
	return w
}

func keyWindow(now time.Time, d time.Duration) time.Time {
	return now.UTC().Truncate(d)
}

func dayStart(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func minuteStart(now time.Time) time.Time { return now.UTC().Truncate(time.Minute) }

func (s *Store) keyLimit(sub ingest.QuotaSubject, now time.Time) (*window, *ingest.RateLimit) {
	p := sub.KeyRateLimit
	if p == nil || p.Limit <= 0 || p.Window <= 0 {
		return nil, nil
	}
	start := keyWindow(now, p.Window)
	w := get(s.keyWin, sub.KeyID).at(start)
	if w.n >= p.Limit {
		return w, &ingest.RateLimit{
			Categories: []ingest.Category{ingest.CategoryError}, Scope: ingest.ScopeKey,
			Reason: ingest.ReasonKeyQuota, Until: start.Add(p.Window),
		}
	}
	return w, nil
}

func (s *Store) dailyLimit(sub ingest.QuotaSubject, now time.Time) (*window, *ingest.RateLimit) {
	if sub.DailyCap <= 0 {
		return nil, nil
	}
	start := dayStart(now)
	w := get(s.daily, sub.ProjectID).at(start)
	if w.n >= sub.DailyCap {
		return w, &ingest.RateLimit{
			Categories: []ingest.Category{ingest.CategoryError}, Scope: ingest.ScopeProject,
			Reason: ingest.ReasonProjectQuota, Until: start.Add(24 * time.Hour),
		}
	}
	return w, nil
}

func (s *Store) sessionLimit(sub ingest.QuotaSubject, now time.Time) (*window, *ingest.RateLimit) {
	start := minuteStart(now)
	w := get(s.sessions, sub.ProjectID).at(start)
	if w.n >= s.cfg.SessionsPerMinute {
		return w, &ingest.RateLimit{
			Categories: []ingest.Category{ingest.CategorySession}, Scope: ingest.ScopeProject,
			Reason: ingest.ReasonProjectQuota, Until: start.Add(time.Minute),
		}
	}
	return w, nil
}

func (s *Store) checkInLimit(sub ingest.QuotaSubject, slug string, now time.Time) (*window, *ingest.RateLimit) {
	start := minuteStart(now)
	w := get(s.checkins, slugKey{sub.KeyID, slug}).at(start)
	if w.n >= s.cfg.CheckInsPerMinute {
		return w, &ingest.RateLimit{
			Categories: []ingest.Category{ingest.CategoryMonitor}, Scope: ingest.ScopeKey,
			Reason: ingest.ReasonKeyQuota, Until: start.Add(time.Minute),
		}
	}
	return w, nil
}

// Active reports limits that cover a whole category for the subject. Per-slug check-in limits are not
// reported here (they cover one monitor only); Consume applies them.
func (s *Store) Active(sub ingest.QuotaSubject, now time.Time) []ingest.RateLimit {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ingest.RateLimit
	for _, f := range []func(ingest.QuotaSubject, time.Time) (*window, *ingest.RateLimit){s.keyLimit, s.dailyLimit, s.sessionLimit} {
		if _, l := f(sub, now); l != nil {
			out = append(out, *l)
		}
	}
	return out
}

// Consume takes one unit per item, in order.
func (s *Store) Consume(sub ingest.QuotaSubject, items []ingest.QuotaItem, now time.Time) []ingest.QuotaDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	out := make([]ingest.QuotaDecision, len(items))
	for i, it := range items {
		switch it.Category {
		case ingest.CategoryError:
			out[i] = s.consumeError(sub, now)
		case ingest.CategoryMonitor:
			w, l := s.checkInLimit(sub, it.MonitorSlug, now)
			if l != nil {
				out[i] = ingest.QuotaDecision{Limit: l}
				continue
			}
			w.n++
			out[i] = ingest.QuotaDecision{Allowed: true}
		case ingest.CategorySession:
			w, l := s.sessionLimit(sub, now)
			if l != nil {
				out[i] = ingest.QuotaDecision{Limit: l}
				continue
			}
			w.n++
			out[i] = ingest.QuotaDecision{Allowed: true}
		default: // internal and every category without a quota
			out[i] = ingest.QuotaDecision{Allowed: true}
		}
	}
	return out
}

func (s *Store) consumeError(sub ingest.QuotaSubject, now time.Time) ingest.QuotaDecision {
	kw, kl := s.keyLimit(sub, now)
	if kl != nil {
		return ingest.QuotaDecision{Limit: kl}
	}
	dw, dl := s.dailyLimit(sub, now)
	if dl != nil {
		return ingest.QuotaDecision{Limit: dl}
	}
	if sub.SpikeSampling && s.sampledOut(sub.ProjectID, now) {
		return ingest.QuotaDecision{Sampled: true}
	}
	if kw != nil {
		kw.n++
	}
	if dw != nil {
		dw.n++
	}
	return ingest.QuotaDecision{Allowed: true}
}

// sampledOut records one offered error and reports whether spike sampling drops it. A minute is a spike
// when its offered count exceeds max(SpikeMinPerMinute, SpikeMultiplier × baseline); then one event in
// ceil(count / threshold) is kept (deterministic, so tests and operators see stable numbers).
func (s *Store) sampledOut(project int64, now time.Time) bool {
	sp, ok := s.spikes[project]
	if !ok {
		sp = &spike{}
		s.spikes[project] = sp
	}
	minute := now.Unix() / 60
	threshold := math.Max(float64(s.cfg.SpikeMinPerMinute), s.cfg.SpikeMultiplier*sp.baseline(minute))
	n := sp.add(minute)
	if float64(n) <= threshold {
		return false
	}
	ratio := int64(math.Ceil(float64(n) / threshold))
	return n%ratio != 0
}

// Refund gives back the quota of allowed items.
func (s *Store) Refund(sub ingest.QuotaSubject, items []ingest.QuotaItem, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dec := func(w *window) {
		if w != nil && w.n > 0 {
			w.n--
		}
	}
	for _, it := range items {
		switch it.Category {
		case ingest.CategoryError:
			if p := sub.KeyRateLimit; p != nil && p.Limit > 0 && p.Window > 0 {
				dec(get(s.keyWin, sub.KeyID).at(keyWindow(now, p.Window)))
			}
			if sub.DailyCap > 0 {
				dec(get(s.daily, sub.ProjectID).at(dayStart(now)))
			}
		case ingest.CategoryMonitor:
			dec(get(s.checkins, slugKey{sub.KeyID, it.MonitorSlug}).at(minuteStart(now)))
		case ingest.CategorySession:
			dec(get(s.sessions, sub.ProjectID).at(minuteStart(now)))
		}
	}
}

// prune drops per-slug check-in windows older than the current minute, every 1,024 calls, so many
// distinct slugs cannot grow the map without bound.
func (s *Store) prune(now time.Time) {
	s.calls++
	if s.calls%1024 != 0 {
		return
	}
	cur := minuteStart(now)
	for k, w := range s.checkins {
		if w.start.Before(cur) {
			delete(s.checkins, k)
		}
	}
}
