package sqlitesearch

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/platform/db"
)

func mustParse(t *testing.T, q string) search.Query {
	t.Helper()
	p, err := search.Parse(q)
	if err != nil {
		t.Fatalf("Parse(%q): %v", q, err)
	}
	return p
}

func ids(r search.Result) []int64 {
	out := []int64{}
	for _, i := range r.Issues {
		out = append(out, i.ID)
	}
	return out
}

func TestRunFilters(t *testing.T) {
	s, _ := fixtureSearcher(t)
	ctx := context.Background()
	cases := []struct {
		q    string
		want []int64 // last seen order: 7, 3, 1, 6, 4, 2, 5
	}{
		{"", []int64{7, 3, 1, 6, 4, 2, 5}},
		{"is:unresolved", []int64{7, 3, 1, 6}},
		{"is:resolved", []int64{2}},
		{"is:ignored", []int64{4, 5}},
		{"is:archived", []int64{4, 5}},
		{"is:regressed", []int64{3}},
		{"is:snoozed", []int64{4}},
		{"is:assigned", []int64{3, 1, 6}},
		{"is:unassigned", []int64{7, 4, 2, 5}},
		{"!is:resolved", []int64{7, 3, 1, 6, 4, 5}},
		{"!is:regressed", []int64{7, 1, 6, 4, 2, 5}},
		{"!is:[resolved,ignored]", []int64{7, 3, 1, 6}},
		{"is:[resolved,regressed]", []int64{3, 2}},
		{"is:unresolved is:unassigned", []int64{7}},
		{"is:unresolved is:resolved", []int64{}},
		{"assigned:me", []int64{1, 6}},
		{"assigned:8", []int64{3}},
		{"assigned:none", []int64{7, 4, 2, 5}},
		{"assigned:[8,none]", []int64{7, 3, 4, 2, 5}},
		{"!assigned:7", []int64{7, 3, 4, 2, 5}},
		{"!assigned:[7,none]", []int64{3}},
		{"level:error", []int64{3, 1, 6, 5}},
		{"level:[fatal,warning]", []int64{4, 2}},
		{"!level:error", []int64{7, 4, 2}},
		{"project:billing-api", []int64{7, 6}},
		{"!project:billing-api", []int64{3, 1, 4, 2, 5}},
		{"project:[web-shop,billing-api] !project:web-shop", []int64{7, 6}},
		{"project:web-shop project:billing-api", []int64{}},
		{"release:web-shop@1.1.0", []int64{3, 2}},
		{"environment:production", []int64{3, 1, 6, 4, 5}},
		{"!environment:production", []int64{7, 2}},
		{"browser.name:Chrome", []int64{3, 1, 6}},
		{"browser.name:[Firefox,Safari]", []int64{1, 2}},
		{"browser.name:Chrome environment:production project:web-shop", []int64{3, 1}},
		{"browser.name:Opera", []int64{}},
		{"TypeError", []int64{1, 6}},
		{"typeerror", []int64{1, 6}},
		{`"cannot read property"`, []int64{1}},
		{"views.py", []int64{2}},
		{"cart", []int64{3, 1}},
		{"cart TypeError", []int64{1}},
		{"cart_", []int64{3}},
		{"db", []int64{5}},
		{"_1", []int64{3}},
		{"'sku'", []int64{3}},
		{"NOT", []int64{1, 6}}, // an FTS5 keyword, matched as text ("cannot", "not a function")
		{`"x is \"not\""`, []int64{}},
		{"100%", []int64{}},
		{"TypeError is:unresolved project:web-shop", []int64{1}},
		{"first-seen:-24h", []int64{7}},
		{"last-seen:-24h", []int64{7, 3, 1}},
		{"last-seen:+7d", []int64{4, 2, 5}},
		{"!last-seen:+7d", []int64{7, 3, 1, 6}},
		{"first-seen:>2026-11-05", []int64{7, 6, 4, 5}},
		{"first-seen:>=2026-11-06", []int64{7, 6, 4, 5}},
		{"first-seen:2026-11-04", []int64{3}},
		{"last-seen:<2026-11-11", []int64{5}},
		{"last-seen:<=2026-11-11", []int64{2, 5}},
		{"times-seen:>100", []int64{3, 1, 6}},
		{"times-seen:1", []int64{5}},
		{"times-seen:>=1k", []int64{6}},
		{"users:>=12", []int64{3, 1, 6}},
		{"!users:>10", []int64{7, 4, 2, 5}},
	}
	for _, c := range cases {
		t.Run(c.q, func(t *testing.T) {
			q := mustParse(t, c.q)
			q.Viewer = 7
			r, err := s.Run(ctx, q, search.Page{Limit: 100})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := ids(r); !reflect.DeepEqual(got, c.want) {
				t.Errorf("ids = %v, want %v", got, c.want)
			}
			if r.NextCursor != "" {
				t.Errorf("NextCursor = %q on the only page", r.NextCursor)
			}
		})
	}
}

func TestRunRow(t *testing.T) {
	s, _ := fixtureSearcher(t)
	r, err := s.Run(context.Background(), mustParse(t, "is:regressed"), search.Page{})
	if err != nil || len(r.Issues) != 1 {
		t.Fatalf("Run = %+v, %v", r, err)
	}
	want := search.Issue{ID: 3, ProjectID: 1, ProjectSlug: "web-shop", ShortID: 3, Title: "KeyError: 'sku'",
		Culprit: "shop/cart_1.py in add_item", Level: "error", Status: "unresolved", Regressed: true,
		FirstSeen: t0 + 3*day, LastSeen: now - 2*hour, TimesSeen: 120, UserCount: 12, AssigneeUserID: 8}
	if r.Issues[0] != want {
		t.Fatalf("row = %+v\nwant  %+v", r.Issues[0], want)
	}
	if got := r.Issues[0].ShortName(); got != "WEB-SHOP-3" {
		t.Errorf("ShortName = %q", got)
	}
	r, _ = s.Run(context.Background(), mustParse(t, "is:snoozed"), search.Page{})
	if len(r.Issues) != 1 || !r.Issues[0].Snoozed || r.Issues[0].Status != "ignored" {
		t.Errorf("snoozed row = %+v", r.Issues)
	}
}

func TestRunScope(t *testing.T) {
	s, _ := fixtureSearcher(t)
	ctx := context.Background()
	q := mustParse(t, "is:unresolved")
	q.ProjectIDs = []int64{2}
	r, err := s.Run(ctx, q, search.Page{})
	if err != nil || !reflect.DeepEqual(ids(r), []int64{7, 6}) {
		t.Fatalf("scope [2]: %v, %v", ids(r), err)
	}
	// project: cannot widen the scope.
	q = mustParse(t, "project:web-shop")
	q.ProjectIDs = []int64{2}
	if r, err = s.Run(ctx, q, search.Page{}); err != nil || len(r.Issues) != 0 {
		t.Fatalf("project outside scope: %v, %v", ids(r), err)
	}
	q = mustParse(t, "")
	q.ProjectIDs = []int64{}
	if r, err = s.Run(ctx, q, search.Page{}); err != nil || len(r.Issues) != 0 {
		t.Fatalf("empty scope: %v, %v", ids(r), err)
	}
}

func TestRunSorts(t *testing.T) {
	s, _ := fixtureSearcher(t)
	cases := map[search.Sort][]int64{
		search.SortLastSeen:  {7, 3, 1, 6, 4, 2, 5},
		search.SortFirstSeen: {7, 6, 5, 4, 3, 2, 1},
		search.SortTimesSeen: {6, 1, 3, 2, 4, 7, 5},
		search.SortUsers:     {6, 1, 3, 2, 7, 5, 4}, // 7 and 5 tie on 1 user: id descending
		"freq":               {6, 1, 3, 2, 4, 7, 5},
	}
	for srt, want := range cases {
		q := mustParse(t, "")
		q.Sort = srt
		r, err := s.Run(context.Background(), q, search.Page{})
		if err != nil {
			t.Fatalf("%s: %v", srt, err)
		}
		if got := ids(r); !reflect.DeepEqual(got, want) {
			t.Errorf("sort %s = %v, want %v", srt, got, want)
		}
	}
}

func TestRunErrors(t *testing.T) {
	s, _ := fixtureSearcher(t)
	ctx := context.Background()
	check := func(name string, q search.Query, page search.Page, wantPos int) {
		t.Helper()
		_, err := s.Run(ctx, q, page)
		var qe *search.Error
		if !errors.As(err, &qe) || !errors.Is(err, search.ErrInvalidQuery) {
			t.Errorf("%s: err = %v, want *search.Error", name, err)
			return
		}
		if qe.Pos != wantPos {
			t.Errorf("%s: Pos = %d, want %d (%v)", name, qe.Pos, wantPos, err)
		}
	}
	check("unknown project", mustParse(t, "level:error project:nope"), search.Page{}, 12)
	check("assigned:me without viewer", mustParse(t, "assigned:me"), search.Page{}, 0)
	q := mustParse(t, "")
	q.Sort = "priority"
	check("bad sort", q, search.Page{}, -1)
	check("limit", mustParse(t, ""), search.Page{Limit: 101}, -1)
	other := search.EncodeCursor(mustParse(t, "is:resolved"), 1, 1)
	check("foreign cursor", mustParse(t, ""), search.Page{Cursor: other}, -1)
	check("garbage cursor", mustParse(t, ""), search.Page{Cursor: "!!"}, -1)
}

// collect pages through q with the given page size.
func collect(t *testing.T, s *Searcher, q search.Query, limit int) ([]int64, int) {
	t.Helper()
	var all []int64
	cursor, pages := "", 0
	for {
		r, err := s.Run(context.Background(), q, search.Page{Limit: limit, Cursor: cursor})
		if err != nil {
			t.Fatalf("Run page %d: %v", pages, err)
		}
		pages++
		if len(r.Issues) > limit {
			t.Fatalf("page of %d > limit %d", len(r.Issues), limit)
		}
		all = append(all, ids(r)...)
		if r.NextCursor == "" {
			return all, pages
		}
		cursor = r.NextCursor
		if pages > 10_000 {
			t.Fatal("no end of pages")
		}
	}
}

func TestPagination(t *testing.T) {
	s, _ := bigSearcher(t, 1500)
	for _, qs := range []string{"", "is:unresolved project:web-shop", "TypeError", "browser.name:Chrome is:resolved", "level:error"} {
		for _, srt := range []search.Sort{search.SortLastSeen, search.SortFirstSeen, search.SortTimesSeen, search.SortUsers} {
			q := mustParse(t, qs)
			q.Sort = srt
			whole, err := s.Run(context.Background(), q, search.Page{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			// Ground truth without cursors: everything through pages of 100 equals pages of 7.
			big, _ := collect(t, s, q, 100)
			small, pages := collect(t, s, q, 7)
			if !reflect.DeepEqual(big, small) {
				t.Fatalf("%q sort %s: pages of 7 differ from pages of 100 (%d vs %d issues)", qs, srt, len(small), len(big))
			}
			if !reflect.DeepEqual(big[:len(whole.Issues)], ids(whole)) {
				t.Fatalf("%q sort %s: first page differs", qs, srt)
			}
			seen := map[int64]bool{}
			for _, id := range small {
				if seen[id] {
					t.Fatalf("%q sort %s: issue %d twice", qs, srt, id)
				}
				seen[id] = true
			}
			// limit+1 rows are read, so there is never a trailing empty page.
			if want := max((len(small)+6)/7, 1); pages != want {
				t.Errorf("%q sort %s: %d pages for %d issues", qs, srt, pages, len(small))
			}
		}
	}
}

func TestPaginationStableUnderWrites(t *testing.T) {
	s, d := fixtureSearcher(t)
	ctx := context.Background()
	q := mustParse(t, "")
	p1, err := s.Run(ctx, q, search.Page{Limit: 3})
	if err != nil || !reflect.DeepEqual(ids(p1), []int64{7, 3, 1}) || p1.NextCursor == "" {
		t.Fatalf("page 1 = %v, %q, %v", ids(p1), p1.NextCursor, err)
	}
	// Issue 5 gets a new event and jumps to the top; issue 3 (already shown) too. Neither appears twice
	// and nothing after the cursor is skipped.
	write(t, d, func(ctx context.Context, tx bun.Tx) error {
		return exec(ctx, tx, `UPDATE issues SET last_seen = ?, times_seen = times_seen + 1 WHERE id IN (3, 5)`, now)
	})
	p2, err := s.Run(ctx, q, search.Page{Limit: 3, Cursor: p1.NextCursor})
	if err != nil || !reflect.DeepEqual(ids(p2), []int64{6, 4, 2}) {
		t.Fatalf("page 2 = %v, %v", ids(p2), err)
	}
	if p2.NextCursor != "" {
		t.Fatalf("page 2 is the last page, NextCursor = %q", p2.NextCursor)
	}

	// Ties: users sort, pages of one, 7 and 5 share user_count 1.
	q.Sort = search.SortUsers
	got, _ := collect(t, s, q, 1)
	if want := []int64{6, 1, 3, 2, 7, 5, 4}; !reflect.DeepEqual(got, want) {
		t.Fatalf("users pages of 1 = %v, want %v", got, want)
	}
}

func TestStatusCounts(t *testing.T) {
	s, _ := fixtureSearcher(t)
	cases := map[string]search.StatusCounts{
		"":                                     {Unresolved: 4, Resolved: 1, Ignored: 2, Regressed: 1, Snoozed: 1},
		"project:web-shop is:resolved":         {Unresolved: 2, Resolved: 1, Ignored: 2, Regressed: 1, Snoozed: 1},
		"TypeError":                            {Unresolved: 2},
		"is:assigned !is:regressed":            {Unresolved: 3, Regressed: 1}, // status terms are ignored
		"environment:production":               {Unresolved: 3, Ignored: 2, Regressed: 1, Snoozed: 1},
		"project:web-shop project:billing-api": {},
	}
	for qs, want := range cases {
		got, err := s.StatusCounts(context.Background(), mustParse(t, qs))
		if err != nil {
			t.Fatalf("%q: %v", qs, err)
		}
		if got != want {
			t.Errorf("StatusCounts(%q) = %+v, want %+v", qs, got, want)
		}
	}
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestIssueFacets(t *testing.T) {
	s, _ := fixtureSearcher(t)
	ctx := context.Background()
	got, err := s.IssueFacets(ctx, 1, search.FacetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Key != "browser.name" || got[1].Key != "environment" || got[2].Key != "release" {
		t.Fatalf("keys = %+v", got)
	}
	b := got[0]
	if b.Total != 500 || len(b.Values) != 2 || b.Values[0].Value != "Chrome" || b.Values[0].Count != 300 ||
		!approx(b.Values[0].Percent, 60) || b.Values[1].Value != "Firefox" || !approx(b.Values[1].Percent, 40) {
		t.Fatalf("browser.name = %+v", b)
	}
	got, err = s.IssueFacets(ctx, 1, search.FacetOptions{Keys: []string{"browser.name"}, Top: 1})
	if err != nil || len(got) != 1 || got[0].Total != 500 || len(got[0].Values) != 1 || !approx(got[0].Values[0].Percent, 60) {
		t.Fatalf("top 1 = %+v, %v", got, err)
	}
	if got, err = s.IssueFacets(ctx, 999, search.FacetOptions{}); err != nil || len(got) != 0 {
		t.Fatalf("missing issue = %+v, %v", got, err)
	}
}

func TestQueryFacets(t *testing.T) {
	s, _ := fixtureSearcher(t)
	ctx := context.Background()
	got, err := s.QueryFacets(ctx, mustParse(t, "is:unresolved"), search.FacetOptions{Keys: []string{"browser.name", "environment"}})
	if err != nil || len(got) != 2 {
		t.Fatalf("QueryFacets = %+v, %v", got, err)
	}
	b, e := got[0], got[1]
	// Issues 7, 3, 1, 6: Chrome 120 + 300 + 2000, Firefox 200.
	if b.Key != "browser.name" || b.Total != 2620 || b.Values[0] != (search.FacetValue{Value: "Chrome", Count: 2420, Percent: 2420 * 100.0 / 2620}) ||
		b.Values[1].Value != "Firefox" {
		t.Errorf("browser.name = %+v", b)
	}
	if e.Key != "environment" || e.Total != 2623 || e.Values[0].Value != "production" || e.Values[1] != (search.FacetValue{Value: "staging", Count: 3, Percent: 300.0 / 2623}) {
		t.Errorf("environment = %+v", e)
	}
	// The first two issues by last seen (7, 3) only.
	got, err = s.QueryFacets(ctx, mustParse(t, "is:unresolved"), search.FacetOptions{Keys: []string{"browser.name"}, MaxIssues: 2})
	if err != nil || len(got) != 1 || got[0].Total != 120 {
		t.Errorf("MaxIssues 2 = %+v, %v", got, err)
	}
	if got, err = s.QueryFacets(ctx, mustParse(t, "is:resolved is:unresolved"), search.FacetOptions{}); err != nil || len(got) != 0 {
		t.Errorf("empty query = %+v, %v", got, err)
	}
}

func TestDriverRegistered(t *testing.T) {
	d := openDB(t)
	s, err := search.Drivers.Open(db.Engine, search.Config{DB: d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(context.Background(), mustParse(t, "is:unresolved"), search.Page{}); err != nil {
		t.Fatal(err)
	}
	if _, err := search.Drivers.Open(db.Engine, search.Config{DB: "nope"}); err == nil {
		t.Fatal("wrong DB type accepted")
	}
}
