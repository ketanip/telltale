package activityview

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var (
	ctx  = context.Background()
	base = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
)

var actions = []string{"issue.resolve", "issue.assign", "issue.comment", "issue.note", "project.update", "key.disable", "token.create"}

type row struct {
	at      time.Time
	actor   activity.Actor
	action  string
	tType   string
	tID     int64
	project int64
}

// seed writes n made-up entries spread over 30 days, with many sharing a millisecond so the id
// tie-break matters. It returns them in insertion order (id = index+1).
func seed(t *testing.T, d *db.DB, n int) []row {
	t.Helper()
	rows := make([]row, 0, n)
	for i := range n {
		var a activity.Actor
		switch i % 5 {
		case 0, 1:
			a = activity.UserActor(int64(1+i%3), fmt.Sprintf("user-%d", 1+i%3), activity.ViaUI)
		case 2, 3:
			a = activity.AgentActor(int64(10+i%2), fmt.Sprintf("agent-%d", 10+i%2), activity.ViaMCP, activity.TrustApproval)
		default:
			a = activity.SystemActor("retention")
		}
		r := row{
			at:     base.Add(time.Duration(i/3) * 9 * time.Minute), // groups of 3 share a timestamp
			actor:  a,
			action: actions[i%len(actions)],
			tType:  "issue", tID: int64(1 + i%40),
			project: int64(i % 4), // 0 = org-wide
		}
		if strings.HasPrefix(r.action, "token.") {
			r.tType, r.tID, r.project = "token", int64(1+i%3), 0
		}
		rows = append(rows, r)
	}
	err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for _, r := range rows {
			if err := activity.Record(ctx, tx, r.at, r.actor, activity.Entry{Action: r.action, TargetType: r.tType,
				TargetID: r.tID, ProjectID: r.project, Details: map[string]any{"note": "=cmd"}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func setup(t *testing.T, n int) (*Service, *db.DB, []row) {
	t.Helper()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows := seed(t, d, n)
	return New(d, clock.NewFake(base.Add(40*24*time.Hour))), d, rows
}

// match is the reference implementation of Filter.
func (f Filter) match(r row) bool {
	if f.ActorType != "" && r.actor.Type != f.ActorType {
		return false
	}
	if f.ActorID != 0 && (r.actor.ID == nil || *r.actor.ID != f.ActorID) {
		return false
	}
	if f.Action != "" {
		if strings.HasSuffix(f.Action, ".") {
			if !strings.HasPrefix(r.action, f.Action) {
				return false
			}
		} else if r.action != f.Action {
			return false
		}
	}
	if f.ProjectID != 0 && r.project != f.ProjectID {
		return false
	}
	if f.TargetType != "" && (r.tType != f.TargetType || (f.TargetID != 0 && r.tID != f.TargetID)) {
		return false
	}
	if !f.From.IsZero() && (r.at.Before(f.From) || !r.at.Before(f.To)) {
		return false
	}
	return true
}

func expected(rows []row, f Filter) []int64 {
	var ids []int64
	for i := len(rows) - 1; i >= 0; i-- { // ids grow with time, so newest first = reverse insertion
		if f.match(rows[i]) {
			ids = append(ids, int64(i+1))
		}
	}
	return ids
}

func from() time.Time { return base.Add(5 * 24 * time.Hour) }
func to() time.Time   { return base.Add(12 * 24 * time.Hour) }

func filters() map[string]Filter {
	return map[string]Filter{
		"date only":           {From: from(), To: to()},
		"actor type agent":    {ActorType: activity.ActorAgent, From: from(), To: to()},
		"actor type system":   {ActorType: activity.ActorSystem, From: from(), To: to()},
		"one user":            {ActorType: activity.ActorUser, ActorID: 2, From: from(), To: to()},
		"one agent":           {ActorType: activity.ActorAgent, ActorID: 11, From: from(), To: to()},
		"exact action":        {Action: "issue.resolve", From: from(), To: to()},
		"action prefix":       {Action: "issue.", From: from(), To: to()},
		"project":             {ProjectID: 2, From: from(), To: to()},
		"project+agent":       {ProjectID: 3, ActorType: activity.ActorAgent, From: from(), To: to()},
		"project+prefix":      {ProjectID: 1, Action: "issue.", From: from(), To: to()},
		"agent+action":        {ActorType: activity.ActorAgent, ActorID: 10, Action: "issue.comment", From: from(), To: to()},
		"type+prefix":         {ActorType: activity.ActorUser, Action: "issue.", From: from(), To: to()},
		"target":              {TargetType: "issue", TargetID: 7},
		"target+time":         {TargetType: "issue", TargetID: 7, From: from(), To: to()},
		"target+agent":        {TargetType: "issue", TargetID: 9, ActorType: activity.ActorAgent},
		"token target":        {TargetType: "token", TargetID: 2},
		"everything":          {ActorType: activity.ActorAgent, ActorID: 11, Action: "issue.", ProjectID: 1, From: from(), To: to()},
		"target type + range": {TargetType: "token", From: from(), To: to()},
	}
}

func TestPaginationMatchesReference(t *testing.T) {
	s, _, rows := setup(t, 3000)
	for name, f := range filters() {
		t.Run(name, func(t *testing.T) {
			want := expected(rows, f)
			if len(want) == 0 {
				t.Fatal("filter matches nothing; the seed is wrong")
			}
			for _, limit := range []int{1, 7, 50, 500} {
				if limit == 1 && len(want) > 300 {
					continue
				}
				var got []int64
				cursor := ""
				for pages := 0; ; pages++ {
					p, err := s.List(ctx, f, limit, cursor)
					if err != nil {
						t.Fatal(err)
					}
					if len(p.Entries) > limit {
						t.Fatalf("page of %d > limit %d", len(p.Entries), limit)
					}
					for _, e := range p.Entries {
						got = append(got, e.ID)
					}
					if p.Next == "" {
						break
					}
					if len(p.Entries) != limit {
						t.Fatalf("short page %d with a next cursor", len(p.Entries))
					}
					cursor = p.Next
					if pages > 10_000 {
						t.Fatal("no end")
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("limit %d: got %d ids, want %d (first got %v want %v)", limit, len(got), len(want), head(got), head(want))
				}
			}
		})
	}
}

func head(s []int64) []int64 { return s[:min(5, len(s))] }

func TestEntryFields(t *testing.T) {
	s, _, rows := setup(t, 20)
	p, err := s.List(ctx, Filter{From: base, To: base.Add(time.Hour)}, 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) == 0 {
		t.Fatal("no entries")
	}
	for _, e := range p.Entries {
		r := rows[e.ID-1]
		if e.Action != r.action || e.ActorType != string(r.actor.Type) || e.ActorName != r.actor.Name || !e.CreatedAt.Equal(r.at) {
			t.Fatalf("entry %+v vs %+v", e, r)
		}
		if e.IsAgent() != r.actor.IsAgent() || (e.IsAgent() && e.TrustLevel != activity.TrustApproval) {
			t.Fatalf("agent marking: %+v", e)
		}
		if (r.project == 0) != (e.ProjectID == nil) || (r.actor.ID == nil) != (e.ActorID == nil) {
			t.Fatalf("nullable ids: %+v", e)
		}
		if string(e.Details) != `{"note":"=cmd"}` {
			t.Fatalf("details %s", e.Details)
		}
	}
}

func TestAgentActivityAndTimeline(t *testing.T) {
	s, _, rows := setup(t, 1000)
	p, err := s.AgentActivity(ctx, 10, base, base.Add(30*24*time.Hour), 500, "")
	if err != nil {
		t.Fatal(err)
	}
	want := expected(rows, Filter{ActorType: activity.ActorAgent, ActorID: 10, From: base, To: base.Add(30 * 24 * time.Hour)})
	if len(p.Entries) != min(500, len(want)) || p.Entries[0].ID != want[0] {
		t.Fatalf("agent view: %d entries", len(p.Entries))
	}
	for _, e := range p.Entries {
		if !e.IsAgent() || *e.ActorID != 10 {
			t.Fatalf("not agent 10: %+v", e)
		}
	}
	tl, err := s.Timeline(ctx, "issue", 3, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(tl.Entries); got != len(expected(rows, Filter{TargetType: "issue", TargetID: 3})) {
		t.Fatalf("timeline %d entries", got)
	}
	if _, err := s.Timeline(ctx, "", 3, 10, ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.AgentActivity(ctx, 0, base, base.Add(time.Hour), 10, ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestValidation(t *testing.T) {
	s, _, _ := setup(t, 1)
	bad := map[string]Filter{
		"no bounds":          {},
		"lower bound only":   {From: base},
		"upper bound only":   {To: base},
		"inverted":           {From: base.Add(time.Hour), To: base},
		"too long":           {From: base, To: base.Add(MaxRange + time.Hour)},
		"actor id no type":   {ActorID: 3, From: base, To: base.Add(time.Hour)},
		"system with id":     {ActorType: activity.ActorSystem, ActorID: 3, From: base, To: base.Add(time.Hour)},
		"bad actor type":     {ActorType: "robot", From: base, To: base.Add(time.Hour)},
		"target id no type":  {TargetID: 3, From: base, To: base.Add(time.Hour)},
		"bad action":         {Action: "Issue.Resolve", From: base, To: base.Add(time.Hour)},
		"sql in action":      {Action: "x' OR 1=1 --", From: base, To: base.Add(time.Hour)},
		"target, half range": {TargetType: "issue", TargetID: 1, From: base},
		"target type only":   {TargetType: "issue"},
	}
	for name, f := range bad {
		if _, err := s.List(ctx, f, 10, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, c := range []string{"!!", "bm90LWEtY3Vyc29y", encodeCursor(cursorKey{at: 1, id: 0})} {
		if _, err := s.List(ctx, Filter{From: base, To: base.Add(time.Hour)}, 10, c); !errors.Is(err, ErrCursor) {
			t.Errorf("cursor %q: %v", c, err)
		}
	}
	// Limits are clamped.
	p, err := s.List(ctx, Filter{TargetType: "issue", TargetID: 1}, 10_000, "")
	if err != nil || len(p.Entries) > MaxLimit {
		t.Fatalf("clamp: %d, %v", len(p.Entries), err)
	}
}

func explain(t *testing.T, d *db.DB, q string, args []any) []string {
	t.Helper()
	rows, err := d.Read().QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, nu int
		var detail string
		if err := rows.Scan(&id, &parent, &nu, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	return out
}

// TestQueryPlans pins the driving index for every filter shape, first page and next page, on a fresh
// database and after ANALYZE: SEARCH on the intended index, no SCAN, no temp B-tree.
func TestQueryPlans(t *testing.T) {
	_, d, _ := setup(t, 5000)
	wantIndex := map[string]string{
		"date only":           "activity_log_created",
		"actor type agent":    "activity_log_actor_type",
		"actor type system":   "activity_log_actor_type",
		"one user":            "activity_log_actor",
		"one agent":           "activity_log_actor",
		"exact action":        "activity_log_action",
		"action prefix":       "activity_log_created",
		"project":             "activity_log_project",
		"project+agent":       "activity_log_project",
		"project+prefix":      "activity_log_project",
		"agent+action":        "activity_log_actor",
		"type+prefix":         "activity_log_actor_type",
		"target":              "activity_log_target",
		"target+time":         "activity_log_target",
		"target+agent":        "activity_log_target",
		"token target":        "activity_log_target",
		"everything":          "activity_log_actor",
		"target type + range": "activity_log_created",
	}
	check := func(t *testing.T) {
		for name, f := range filters() {
			for _, c := range []*cursorKey{nil, {at: from().Add(time.Hour).UnixMilli(), id: 2000}} {
				q, args, err := build(f, c, 51)
				if err != nil {
					t.Fatal(err)
				}
				plan := explain(t, d, q, args)
				joined := strings.Join(plan, "\n")
				idx := wantIndex[name]
				if !strings.Contains(joined, "SEARCH activity_log USING INDEX "+idx+" (") {
					t.Errorf("%s (cursor %v): want SEARCH on %s:\n%s", name, c != nil, idx, joined)
				}
				if strings.Contains(joined, "SCAN ") || strings.Contains(joined, "TEMP B-TREE") {
					t.Errorf("%s: scan or sort:\n%s", name, joined)
				}
				if testing.Verbose() {
					t.Logf("%s cursor=%v: %s", name, c != nil, joined)
				}
			}
		}
	}
	t.Run("fresh", check)
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, "ANALYZE")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("analyzed", check)
}

func TestExportCSV(t *testing.T) {
	s, d, rows := setup(t, 1300) // more than two export pages
	f := Filter{From: base, To: base.Add(60 * 24 * time.Hour)}
	var buf bytes.Buffer
	n, err := s.Export(ctx, activity.UserActor(1, "user-1", activity.ViaUI), f, FormatCSV, &buf)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	// The export entry is written first (at the fake now, inside the range), so it is exported too.
	if n != len(rows)+1 || len(recs) != n+1 || !slices.Equal(recs[0], CSVHeader) {
		t.Fatalf("n=%d rows=%d header=%v", n, len(recs), recs[0])
	}
	if recs[1][7] != "activity.export" || recs[1][2] != "user" {
		t.Fatalf("first row %v", recs[1])
	}
	last := recs[len(recs)-1]
	if last[0] != "1" || last[11] != `'{"note":"=cmd"}` && last[11] != `{"note":"=cmd"}` {
		t.Fatalf("last row %v", last)
	}
	// Formula injection: details start with '{' so stay as-is; a name starting with '=' is escaped.
	if got := safeCell("=HYPERLINK(1)"); got != "'=HYPERLINK(1)" {
		t.Fatal(got)
	}
	var export int
	if err := d.Read().QueryRowContext(ctx, `SELECT count(*) FROM activity_log WHERE action = 'activity.export'
		AND actor_type = 'user' AND json_extract(details, '$.format') = 'csv'`).Scan(&export); err != nil || export != 1 {
		t.Fatalf("export entries = %d, %v", export, err)
	}
}

func TestExportJSON(t *testing.T) {
	s, _, rows := setup(t, 1100)
	f := Filter{ActorType: activity.ActorAgent, From: base, To: base.Add(60 * 24 * time.Hour)}
	var buf bytes.Buffer
	n, err := s.Export(ctx, activity.UserActor(1, "user-1", activity.ViaAPI), f, FormatJSON, &buf)
	if err != nil {
		t.Fatal(err)
	}
	var got []Entry
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not one JSON array: %v", err)
	}
	want := expected(rows, f)
	if n != len(want) || len(got) != n {
		t.Fatalf("n=%d got=%d want=%d", n, len(got), len(want))
	}
	for i, e := range got {
		if e.ID != want[i] || !e.IsAgent() || e.TrustLevel == "" {
			t.Fatalf("entry %d = %+v", i, e)
		}
	}
	// Empty result is still valid JSON.
	buf.Reset()
	if _, err := s.Export(ctx, activity.UserActor(1, "user-1", activity.ViaAPI),
		Filter{From: base.Add(-48 * time.Hour), To: base.Add(-24 * time.Hour)}, FormatJSON, &buf); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(buf.String()) != "[]" {
		t.Fatalf("empty export %q", buf.String())
	}
	if _, err := s.Export(ctx, activity.UserActor(1, "u", activity.ViaAPI), f, "xml", &buf); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Export(ctx, activity.UserActor(1, "u", activity.ViaAPI), Filter{}, FormatCSV, &buf); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
