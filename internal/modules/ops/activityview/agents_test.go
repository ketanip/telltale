package activityview

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAgentSummary(t *testing.T) {
	svc, d, rows := setup(t, 600)
	from, to := base.Add(24*time.Hour), base.Add(4*24*time.Hour)
	ny, _ := time.LoadLocation("America/New_York")
	s, err := svc.AgentSummary(ctx, 10, from, to, ny)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{}
	total := 0
	var last time.Time
	for _, r := range rows {
		if r.actor.IsAgent() && *r.actor.ID == 10 {
			if r.at.After(last) {
				last = r.at
			}
			if !r.at.Before(from) && r.at.Before(to) {
				want[r.action]++
				total++
			}
		}
	}
	if s.Total != total || total == 0 || len(s.ByAction) != len(want) {
		t.Fatalf("total %d (want %d), by action %v (want %v)", s.Total, total, s.ByAction, want)
	}
	for i, a := range s.ByAction {
		if want[a.Action] != a.Count || (i > 0 && s.ByAction[i-1].Count < a.Count) {
			t.Fatalf("by action %v, want %v (most frequent first)", s.ByAction, want)
		}
	}
	// New York days: the UTC range starts at 19:00 the day before, so 4 calendar days.
	days := 0
	for _, dc := range s.ByDay {
		days += dc.Count
	}
	if days != total || len(s.ByDay) != 4 || s.ByDay[0].Day != "2026-11-01" {
		t.Fatalf("by day %v", s.ByDay)
	}
	if s.LastAt == nil || !s.LastAt.Equal(last) {
		t.Fatalf("last %v, want %v", s.LastAt, last)
	}
	if _, err := svc.AgentSummary(ctx, 10, from, from.Add(100*24*time.Hour), nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long range: %v", err)
	}
	none, err := svc.AgentSummary(ctx, 999, from, to, nil)
	if err != nil || none.Total != 0 || none.LastAt != nil || len(none.ByDay) != 3 {
		t.Fatalf("unknown agent: %+v %v", none, err)
	}

	for _, q := range []string{agentRangeQuery, agentLastQuery} {
		args := []any{int64(10), from.UnixMilli(), to.UnixMilli()}
		if q == agentLastQuery {
			args = args[:1]
		}
		r, err := d.Read().QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for r.Next() {
			var id, parent, nu int
			var detail string
			_ = r.Scan(&id, &parent, &nu, &detail)
			plan = append(plan, detail)
		}
		_ = r.Close()
		joined := strings.Join(plan, "\n")
		if !strings.Contains(joined, "INDEX activity_log_actor ") || strings.Contains(joined, "TEMP B-TREE") {
			t.Errorf("plan:\n%s", joined)
		}
	}
}
