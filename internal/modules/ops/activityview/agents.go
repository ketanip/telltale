package activityview

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MaxAgentRange is the longest range one AgentSummary covers.
const MaxAgentRange = 92 * 24 * time.Hour

// ActionCount is how often one action was done.
type ActionCount struct {
	Action string `json:"action"`
	Count  int    `json:"count"`
}

// DayCount is the actions of one day (in the summary's time zone).
type DayCount struct {
	Day   string `json:"day"` // YYYY-MM-DD
	Count int    `json:"count"`
}

// AgentSummary is the per-agent activity view (task 11.5): everything agent token TokenID did in
// [From, To), by action and by day, and when it last acted at all.
type AgentSummary struct {
	TokenID  int64
	From, To time.Time
	Total    int
	ByAction []ActionCount // most frequent first
	ByDay    []DayCount    // every day of the range, oldest first, zero days included
	LastAt   *time.Time    // newest entry ever (not only in the range); nil = never acted
}

// agentRangeQuery walks activity_log_actor (actor_type, actor_id, created_at): one equality prefix and a
// range, no sort (TestAgentQueryPlans).
const agentRangeQuery = `SELECT created_at, action FROM activity_log
	WHERE actor_type = 'agent' AND actor_id = ? AND created_at BETWEEN ? AND ?`

// agentLastQuery is a max() over the same index: one probe at the end of the (agent, id) prefix.
const agentLastQuery = `SELECT max(created_at) FROM activity_log WHERE actor_type = 'agent' AND actor_id = ?`

// AgentSummary returns agent tokenID's activity in [from, to) grouped by action and by day in loc (nil =
// UTC). The range must be positive and at most MaxAgentRange.
func (s *Service) AgentSummary(ctx context.Context, tokenID int64, from, to time.Time, loc *time.Location) (AgentSummary, error) {
	out := AgentSummary{TokenID: tokenID, From: from.UTC(), To: to.UTC()}
	if tokenID <= 0 {
		return out, fmt.Errorf("%w: agent view needs a token id", ErrInvalid)
	}
	if !from.Before(to) || to.Sub(from) > MaxAgentRange {
		return out, fmt.Errorf("%w: from must be before to, at most %d days apart", ErrInvalid, int(MaxAgentRange.Hours()/24))
	}
	if loc == nil {
		loc = time.UTC
	}
	rows, err := s.db.Read().QueryContext(ctx, agentRangeQuery, tokenID, from.UnixMilli(), to.UnixMilli()-1)
	if err != nil {
		return out, fmt.Errorf("agent summary: %w", err)
	}
	byAction := map[string]int{}
	byDay := map[string]int{}
	for rows.Next() {
		var at int64
		var action string
		if err := rows.Scan(&at, &action); err != nil {
			_ = rows.Close()
			return out, err
		}
		out.Total++
		byAction[action]++
		byDay[time.UnixMilli(at).In(loc).Format(time.DateOnly)]++
	}
	if err := rows.Close(); err != nil {
		return out, err
	}
	for a, n := range byAction {
		out.ByAction = append(out.ByAction, ActionCount{Action: a, Count: n})
	}
	slices.SortFunc(out.ByAction, func(a, b ActionCount) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Action, b.Action)
	})
	if out.ByAction == nil {
		out.ByAction = []ActionCount{}
	}
	fl := from.In(loc)
	day := time.Date(fl.Year(), fl.Month(), fl.Day(), 0, 0, 0, 0, loc)
	for ; day.Before(to); day = day.AddDate(0, 0, 1) {
		k := day.Format(time.DateOnly)
		out.ByDay = append(out.ByDay, DayCount{Day: k, Count: byDay[k]})
	}
	var last sql.NullInt64
	if err := s.db.Read().QueryRowContext(ctx, agentLastQuery, tokenID).Scan(&last); err != nil {
		return out, err
	}
	if last.Valid {
		t := time.UnixMilli(last.Int64).UTC()
		out.LastAt = &t
	}
	return out, nil
}
