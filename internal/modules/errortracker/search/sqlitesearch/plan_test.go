package sqlitesearch

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/search"
)

// explain returns the EXPLAIN QUERY PLAN detail lines of sqlText, indented by depth.
func explain(t *testing.T, s *Searcher, sqlText string, args []any) []string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+sqlText, args...)
	if err != nil {
		t.Fatalf("EXPLAIN %s: %v", sqlText, err)
	}
	defer rows.Close()
	depth := map[int]int{}
	var out []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		depth[id] = depth[parent] + 1
		out = append(out, strings.Repeat("  ", depth[id]-1)+detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// scanIssues matches a full scan of the issues table (alias i) or of a tag table.
var scanIssues = regexp.MustCompile(`^\s*SCAN (i|issues|v|issue_tag_values)\b`)

type planCase struct {
	name    string
	q       string
	scope   []int64
	sort    search.Sort
	cursor  bool
	want    []string // substrings that must appear, each in some line
	sorted  bool     // the rows must come out of the index in order (no temp B-tree for ORDER BY)
	allowTB bool     // a temp B-tree sort is accepted (documented in the spec)
}

func planCases() []planCase {
	web := []int64{1}
	return []planCase{
		{name: "default list", q: "is:unresolved", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)"}},
		{name: "default list next page", q: "is:unresolved", scope: web, cursor: true, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=? AND last_seen<?)"}},
		{name: "sort first seen", q: "is:resolved", scope: web, sort: search.SortFirstSeen, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_first_seen (project_id=? AND status=?)"}},
		{name: "sort times seen next page", q: "is:ignored", scope: web, sort: search.SortTimesSeen, cursor: true, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_times_seen (project_id=? AND status=? AND times_seen<?)"}},
		{name: "sort users", q: "is:unresolved", scope: web, sort: search.SortUsers, allowTB: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_", "USE TEMP B-TREE FOR ORDER BY"}},
		{name: "regressed", q: "is:regressed", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)"}},
		{name: "snoozed", q: "is:snoozed", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)"}},
		{name: "residual filters", q: "is:unresolved level:error times-seen:>100 users:>5 first-seen:-7d !assigned:3", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)"}},
		{name: "project by slug", q: "project:web-shop is:unresolved", sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)"}},
		// Either the status index in order (project as a filter) or the project+status ranges and a sort.
		{name: "two projects", q: "project:[web-shop,billing-api] is:unresolved", allowTB: true,
			want: []string{"SEARCH i USING INDEX issues_"}},
		{name: "time filter on the sort column", q: "is:unresolved last-seen:-24h", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=? AND last_seen>?)"}},
		{name: "all projects", q: "is:unresolved", sorted: true,
			want: []string{"SEARCH i USING INDEX issues_status_last_seen (status=?)"}},
		{name: "all projects next page", q: "is:resolved", cursor: true, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_status_last_seen (status=? AND last_seen<?)"}},
		{name: "assigned to me", q: "assigned:me is:unresolved", sorted: true,
			want: []string{"SEARCH i USING INDEX issues_assignee (assignee_user_id=? AND status=?)"}},
		{name: "text", q: "TypeError", allowTB: true,
			want: []string{"SCAN issues_fts VIRTUAL TABLE INDEX", "SEARCH i USING INTEGER PRIMARY KEY (rowid=?)"}},
		{name: "text in project list", q: "cart_1 is:unresolved", scope: web, allowTB: true,
			want: []string{"SCAN issues_fts VIRTUAL TABLE INDEX", "SEARCH i USING INTEGER PRIMARY KEY (rowid=?)"}},
		{name: "short text", q: "db is:unresolved", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)"}},
		{name: "tag", q: "browser.name:Chrome is:unresolved", scope: web,
			allowTB: true, want: []string{"issue_tag_values_search (project_id=? AND key=? AND value=?)"}},
		{name: "tag list, all projects", q: "release:[web-shop@1.2.0,web-shop@1.3.0]", allowTB: true,
			want: []string{"issue_tag_values_search (project_id=? AND key=? AND value=?)"}},
		{name: "two tags", q: "environment:production browser.name:Safari", scope: web, allowTB: true,
			want: []string{"issue_tag_values_search (project_id=? AND key=? AND value=?)"}},
		{name: "negated tag", q: "!environment:staging is:unresolved", scope: web, sorted: true,
			want: []string{"SEARCH i USING INDEX issues_project_status_last_seen (project_id=? AND status=?)",
				"issue_tag_values_search (project_id=? AND key=? AND value=?)"}},
		{name: "text and tag", q: "TypeError browser.name:Chrome", scope: web, allowTB: true,
			want: []string{"SCAN issues_fts VIRTUAL TABLE INDEX", "issue_tag_values_search (project_id=? AND key=? AND value=?)"}},
	}
}

func (c planCase) query(t *testing.T) search.Query {
	q := mustParse(t, c.q)
	q.ProjectIDs, q.Viewer, q.Sort = c.scope, 3, c.sort
	if q.Sort == "" {
		q.Sort = search.SortLastSeen
	}
	return q
}

func checkPlan(t *testing.T, name string, plan []string, want []string, sorted, allowTB bool) {
	t.Helper()
	text := strings.Join(plan, "\n")
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%s: plan lacks %q:\n%s", name, w, text)
		}
	}
	for _, line := range plan {
		if scanIssues.MatchString(line) {
			t.Errorf("%s: full scan %q:\n%s", name, strings.TrimSpace(line), text)
		}
	}
	tb := strings.Contains(text, "TEMP B-TREE FOR ORDER BY")
	if sorted && tb {
		t.Errorf("%s: sorts instead of reading the index in order:\n%s", name, text)
	}
	if !sorted && !allowTB && tb {
		t.Errorf("%s: unexpected sort:\n%s", name, text)
	}
}

// TestQueryPlans checks EXPLAIN QUERY PLAN of every query shape on 3,000 made-up issues, once as a new
// install (no statistics) and once after ANALYZE (what PRAGMA optimize converges to).
func TestQueryPlans(t *testing.T) {
	s, d := bigSearcher(t, 3000)
	ctx := context.Background()
	for _, phase := range []string{"no stats", "analyzed"} {
		if phase == "analyzed" {
			if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error { return exec(ctx, tx, "ANALYZE") }); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range planCases() {
			q := c.query(t)
			page := search.Page{Limit: 50}
			if c.cursor {
				page.Cursor = search.EncodeCursor(q, now-day, 1500)
			}
			sqlText, args, _, empty, err := s.listSQL(ctx, q, page)
			if err != nil || empty {
				t.Fatalf("%s: listSQL: %v (empty %v)", c.name, err, empty)
			}
			plan := explain(t, s, sqlText, args)
			if testing.Verbose() {
				t.Logf("[%s] %s: %s\n%s", phase, c.name, c.q, strings.Join(plan, "\n"))
			}
			checkPlan(t, phase+"/"+c.name, plan, c.want, c.sorted, c.allowTB)
		}

		// Status tabs of one project.
		sqlText, args, _, err := s.countsSQL(ctx, mustParse(t, "project:web-shop level:error"))
		if err != nil {
			t.Fatal(err)
		}
		plan := explain(t, s, sqlText, args)
		t.Logf("[%s] status counts:\n%s", phase, strings.Join(plan, "\n"))
		checkPlan(t, phase+"/status counts", plan, []string{"SEARCH i USING INDEX issues_project_"}, false, true)

		// Facets over a result set: the matching ids, then the tag rows of each by primary key.
		sqlText, args, _, err = s.queryFacetsSQL(ctx, mustParse(t, "project:web-shop is:unresolved"),
			facetDefaults(search.FacetOptions{Keys: []string{"browser.name", "os.name"}}))
		if err != nil {
			t.Fatal(err)
		}
		plan = explain(t, s, sqlText, args)
		t.Logf("[%s] query facets:\n%s", phase, strings.Join(plan, "\n"))
		checkPlan(t, phase+"/query facets", plan, []string{"SEARCH v USING PRIMARY KEY (issue_id=?",
			"INDEX issues_project_status_last_seen (project_id=? AND status=?)"}, false, true)

		// Facets of one issue.
		sqlText, args = issueFacetsSQL(42, facetDefaults(search.FacetOptions{}))
		plan = explain(t, s, sqlText, args)
		checkPlan(t, phase+"/issue facets", plan, []string{"SEARCH issue_tag_values USING PRIMARY KEY (issue_id=?)"}, false, false)
	}
}
