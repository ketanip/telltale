// Package quotatest is the shared contract suite for ingest.Quotas adapters (CLAUDE.md rule 4). An adapter
// is done when Run passes:
//
//	func TestContract(t *testing.T) { quotatest.Run(t, func(c ingest.QuotaConfig) ingest.Quotas { return New(c) }) }
package quotatest

import (
	"sync"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// Factory builds a fresh, empty adapter.
type Factory func(cfg ingest.QuotaConfig) ingest.Quotas

var t0 = time.Date(2026, 11, 29, 10, 0, 30, 0, time.UTC)

func errItems(n int) []ingest.QuotaItem {
	out := make([]ingest.QuotaItem, n)
	for i := range out {
		out[i] = ingest.QuotaItem{Category: ingest.CategoryError}
	}
	return out
}

func count(ds []ingest.QuotaDecision) (allowed, sampled, limited int) {
	for _, d := range ds {
		switch {
		case d.Sampled:
			sampled++
		case d.Allowed:
			allowed++
		default:
			limited++
		}
	}
	return
}

// Run runs the contract suite.
func Run(t *testing.T, newQuotas Factory) {
	cfg := ingest.DefaultQuotaConfig()
	cfg.CheckInsPerMinute = 3
	cfg.SessionsPerMinute = 5

	t.Run("NoLimitsAllowsEverything", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 1, KeyID: 1}
		a, sm, l := count(q.Consume(s, errItems(500), t0))
		if a != 500 || sm != 0 || l != 0 {
			t.Fatalf("allowed=%d sampled=%d limited=%d, want 500/0/0", a, sm, l)
		}
		if got := q.Active(s, t0); len(got) != 0 {
			t.Fatalf("Active = %v, want none", got)
		}
	})

	t.Run("KeyRateLimit", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 1, KeyID: 7, KeyRateLimit: &ingest.RateLimitPolicy{Limit: 2, Window: time.Minute}}
		ds := q.Consume(s, errItems(3), t0)
		if a, _, l := count(ds); a != 2 || l != 1 {
			t.Fatalf("allowed=%d limited=%d, want 2/1", a, l)
		}
		lim := ds[2].Limit
		if lim == nil || lim.Scope != ingest.ScopeKey || lim.Reason != ingest.ReasonKeyQuota || !lim.Covers(ingest.CategoryError) {
			t.Fatalf("limit = %+v, want key/key_quota covering error", lim)
		}
		if want := t0.Truncate(time.Minute).Add(time.Minute); !lim.Until.Equal(want) {
			t.Fatalf("until = %v, want %v", lim.Until, want)
		}
		if act := q.Active(s, t0); len(act) != 1 || act[0].Reason != ingest.ReasonKeyQuota {
			t.Fatalf("Active = %+v, want the key limit", act)
		}
		// Another key of the same project is not affected.
		other := s
		other.KeyID = 8
		if a, _, _ := count(q.Consume(other, errItems(1), t0)); a != 1 {
			t.Fatal("limit leaked to another key")
		}
		// Next window resets.
		if a, _, _ := count(q.Consume(s, errItems(1), t0.Add(time.Minute))); a != 1 {
			t.Fatal("next window still limited")
		}
	})

	t.Run("DailyCapUntilMidnight", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 3, KeyID: 1, DailyCap: 2}
		ds := q.Consume(s, errItems(3), t0)
		if a, _, l := count(ds); a != 2 || l != 1 {
			t.Fatalf("allowed=%d limited=%d, want 2/1", a, l)
		}
		lim := ds[2].Limit
		midnight := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
		if lim == nil || lim.Scope != ingest.ScopeProject || lim.Reason != ingest.ReasonProjectQuota || !lim.Until.Equal(midnight) {
			t.Fatalf("limit = %+v, want project/project_quota until %v", lim, midnight)
		}
		// Other keys of the same project share the cap.
		s2 := s
		s2.KeyID = 2
		if _, _, l := count(q.Consume(s2, errItems(1), t0)); l != 1 {
			t.Fatal("daily cap not shared across keys of a project")
		}
		if a, _, _ := count(q.Consume(s, errItems(1), midnight)); a != 1 {
			t.Fatal("cap not reset at UTC midnight")
		}
	})

	t.Run("RefundGivesQuotaBack", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 4, KeyID: 4, DailyCap: 1}
		if a, _, _ := count(q.Consume(s, errItems(1), t0)); a != 1 {
			t.Fatal("first event not allowed")
		}
		q.Refund(s, errItems(1), t0)
		if a, _, _ := count(q.Consume(s, errItems(1), t0)); a != 1 {
			t.Fatal("refund did not give the quota back")
		}
		ci := []ingest.QuotaItem{{Category: ingest.CategoryMonitor, MonitorSlug: "job"}}
		for i := 0; i < 3; i++ {
			q.Consume(s, ci, t0)
		}
		q.Refund(s, ci, t0)
		if a, _, _ := count(q.Consume(s, ci, t0)); a != 1 {
			t.Fatal("check-in refund did not give the quota back")
		}
	})

	t.Run("InternalNeverLimited", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 5, KeyID: 5, DailyCap: 1, KeyRateLimit: &ingest.RateLimitPolicy{Limit: 1, Window: time.Hour}}
		items := make([]ingest.QuotaItem, 50)
		for i := range items {
			items[i] = ingest.QuotaItem{Category: ingest.CategoryInternal}
		}
		if a, _, _ := count(q.Consume(s, items, t0)); a != 50 {
			t.Fatal("client reports were limited")
		}
	})

	t.Run("CheckInsPerSlug", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 6, KeyID: 6}
		a := []ingest.QuotaItem{{Category: ingest.CategoryMonitor, MonitorSlug: "a"}}
		var last ingest.QuotaDecision
		for i := 0; i < 4; i++ {
			last = q.Consume(s, a, t0)[0]
		}
		if last.Allowed || last.Limit == nil || last.Limit.Scope != ingest.ScopeKey || !last.Limit.Covers(ingest.CategoryMonitor) {
			t.Fatalf("4th check-in = %+v, want key-scoped monitor limit", last)
		}
		b := []ingest.QuotaItem{{Category: ingest.CategoryMonitor, MonitorSlug: "b"}}
		if !q.Consume(s, b, t0)[0].Allowed {
			t.Fatal("limit of slug a applied to slug b")
		}
		for _, l := range q.Active(s, t0) {
			if l.Covers(ingest.CategoryMonitor) && len(l.Categories) > 0 {
				t.Fatal("per-slug limit reported as category-wide by Active")
			}
		}
		if !q.Consume(s, a, t0.Add(time.Minute))[0].Allowed {
			t.Fatal("check-in limit not reset next minute")
		}
	})

	t.Run("SessionsPerProject", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 7, KeyID: 7}
		items := make([]ingest.QuotaItem, 6)
		for i := range items {
			items[i] = ingest.QuotaItem{Category: ingest.CategorySession}
		}
		ds := q.Consume(s, items, t0)
		if a, _, l := count(ds); a != 5 || l != 1 {
			t.Fatalf("allowed=%d limited=%d, want 5/1", a, l)
		}
		if ds[5].Limit.Scope != ingest.ScopeProject {
			t.Fatalf("session limit scope = %s", ds[5].Limit.Scope)
		}
		if act := q.Active(s, t0); len(act) != 1 || !act[0].Covers(ingest.CategorySession) {
			t.Fatalf("Active = %+v, want the session limit", act)
		}
	})

	t.Run("SpikeSampling", func(t *testing.T) {
		c := cfg
		c.SpikeMinPerMinute = 10
		c.SpikeMultiplier = 10
		q := newQuotas(c)
		s := ingest.QuotaSubject{ProjectID: 8, KeyID: 8, SpikeSampling: true}
		a, sm, l := count(q.Consume(s, errItems(100), t0))
		if l != 0 || sm == 0 || a < 10 || a+sm != 100 {
			t.Fatalf("allowed=%d sampled=%d limited=%d: want some sampled, none limited", a, sm, l)
		}
		off := s
		off.ProjectID, off.SpikeSampling = 9, false
		if a, sm, _ := count(q.Consume(off, errItems(100), t0)); a != 100 || sm != 0 {
			t.Fatal("sampling applied with spike sampling off")
		}
	})

	t.Run("Concurrent", func(t *testing.T) {
		q := newQuotas(cfg)
		s := ingest.QuotaSubject{ProjectID: 10, KeyID: 10, DailyCap: 1000}
		var wg sync.WaitGroup
		var mu sync.Mutex
		allowed := 0
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 200; i++ {
					a, _, _ := count(q.Consume(s, errItems(1), t0))
					mu.Lock()
					allowed += a
					mu.Unlock()
					q.Active(s, t0)
				}
			}()
		}
		wg.Wait()
		if allowed != 1000 {
			t.Fatalf("allowed %d under concurrency, want exactly the cap 1000", allowed)
		}
	})
}
