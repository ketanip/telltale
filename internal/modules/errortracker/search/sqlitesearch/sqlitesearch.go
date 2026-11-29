// Package sqlitesearch is the SQLite adapter of the search.Searcher port (CLAUDE.md rule 5). It
// compiles a search.Query to one SELECT on the read pool that uses the indexes of migrations 0004 and
// 0006 (schema spec sections 3.4, 3.5, 4 and 7):
//
//   - project + status + sort: issues_project_status_{last_seen,first_seen,times_seen}, so the default
//     list (one project, one status, last seen) comes out of the index in order, keyset cursor
//     (sort, id) included, with no sort step. All projects: issues_status_last_seen. assigned:<id>:
//     issues_assignee.
//   - free text of 3+ characters: issues_fts (trigram) drives the query through CROSS JOIN, then one
//     issues primary-key lookup per hit, then a sort of the hits.
//   - tag filters (release:, environment:, browser.name:…): i.id IN (SELECT issue_id FROM
//     issue_tag_values WHERE project_id … AND key = ? AND value …) on the covering index
//     issue_tag_values_search.
//   - level:, times-seen:, users:, first-seen:, last-seen: and short text are checked on the rows the
//     index ranges above select; they have no index of their own (time and count comparisons carry a
//     unary + so they never pull the planner off the sort index; see compile).
//
// Plans are asserted in plan_test.go with EXPLAIN QUERY PLAN.
package sqlitesearch

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

func init() { search.Drivers.Register(db.Engine, New) }

// Searcher implements search.Searcher on SQLite.
type Searcher struct {
	db    bun.IDB
	clock clock.Clock
}

// New builds the SQLite searcher; cfg.DB must be a *db.DB (its read pool is used).
func New(cfg search.Config) (search.Searcher, error) {
	d, ok := cfg.DB.(*db.DB)
	if !ok {
		return nil, fmt.Errorf("sqlitesearch: Config.DB must be a *db.DB, got %T", cfg.DB)
	}
	return newSearcher(d.Read(), cfg.Clock), nil
}

func newSearcher(r bun.IDB, c clock.Clock) *Searcher {
	if c == nil {
		c = clock.System{}
	}
	return &Searcher{db: r, clock: c}
}

const (
	minTrigram = 3 // shortest text the trigram index can match

	issueColumns = `i.id, i.project_id, i.short_id, i.title, i.culprit, i.level, i.status,
	i.regressed_at IS NOT NULL, ` + snoozedExpr + `, i.first_seen, i.last_seen, i.times_seen, i.user_count,
	ifnull(i.assignee_user_id, 0)`

	snoozedExpr = `(i.status = 'ignored' AND (i.ignore_until IS NOT NULL OR i.ignore_until_times_seen IS NOT NULL
	OR i.ignore_until_user_count IS NOT NULL))`
)

var sortColumn = map[search.Sort]string{
	search.SortLastSeen:  "i.last_seen",
	search.SortFirstSeen: "i.first_seen",
	search.SortTimesSeen: "i.times_seen",
	search.SortUsers:     "i.user_count",
}

// compiled is the FROM and WHERE of a query. empty = it can match nothing (skip the database).
type compiled struct {
	from  string
	where []string
	args  []any
	empty bool
}

func (c *compiled) add(cond string, args ...any) {
	c.where = append(c.where, cond)
	c.args = append(c.args, args...)
}

func (c *compiled) whereSQL() string {
	if len(c.where) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(c.where, " AND ")
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// eqOrIn is "col = ?" for one value and "col IN (?, …)" for more (NOT for negate).
func eqOrIn[T any](col string, vals []T, negate bool) (string, []any) {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	switch {
	case len(vals) == 1 && negate:
		return col + " != ?", args
	case len(vals) == 1:
		return col + " = ?", args
	case negate:
		return col + " NOT IN (" + placeholders(len(vals)) + ")", args
	}
	return col + " IN (" + placeholders(len(vals)) + ")", args
}

// Status bits.
const (
	stUnresolved = 1 << iota
	stResolved
	stIgnored
	stAll = stUnresolved | stResolved | stIgnored
)

var statusNames = []struct {
	bit  int
	name string
}{{stUnresolved, "unresolved"}, {stResolved, "resolved"}, {stIgnored, "ignored"}}

// isItem is what one is: value means: the statuses it allows and an extra condition ("" = none).
func isItem(v string) (int, string) {
	switch v {
	case "unresolved":
		return stUnresolved, ""
	case "resolved":
		return stResolved, ""
	case "ignored":
		return stIgnored, ""
	case "regressed":
		return stUnresolved, "i.regressed_at IS NOT NULL"
	case "snoozed":
		return stIgnored, snoozedExpr
	case "assigned":
		return stAll, "i.assignee_user_id IS NOT NULL"
	case "unassigned":
		return stAll, "i.assignee_user_id IS NULL"
	}
	return 0, "0" // the parser only lets the values above through
}

func statusCond(bit int) string {
	for _, s := range statusNames {
		if s.bit == bit {
			return "i.status = '" + s.name + "'"
		}
	}
	return "1"
}

// isFilter turns one is: term into the statuses it allows and an extra condition.
func isFilter(f search.Filter) (int, string) {
	mask, pure := 0, true
	var ors []string
	for _, v := range f.Values {
		m, cond := isItem(v)
		mask |= m
		switch {
		case cond == "":
			ors = append(ors, statusCond(m))
		case m == stAll:
			pure = false
			ors = append(ors, cond)
		default:
			pure = false
			ors = append(ors, "("+statusCond(m)+" AND "+cond+")")
		}
	}
	if pure {
		// The status set alone says it all.
		if f.Negate {
			return stAll &^ mask, ""
		}
		return mask, ""
	}
	expr := "(" + strings.Join(ors, " OR ") + ")"
	if f.Negate {
		return stAll, "NOT " + expr
	}
	return mask, expr
}

// likePattern escapes s for LIKE ... ESCAPE '\'.
func likePattern(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// ftsQuery is an FTS5 query of quoted strings (ANDed); with the trigram tokenizer each matches as a
// substring.
func ftsQuery(terms []string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(parts, " AND ")
}

// projects resolves the query's project scope and project: filters to the set of project ids the
// issues must be in (known = false: any project), minus excluded.
func (s *Searcher) projects(ctx context.Context, q search.Query) (ids []int64, known bool, excluded []int64, err error) {
	var set map[int64]bool
	if q.ProjectIDs != nil {
		known, set = true, map[int64]bool{}
		for _, id := range q.ProjectIDs {
			set[id] = true
		}
	}
	excl := map[int64]bool{}
	for _, f := range q.Filters {
		if f.Kind != search.KindProject {
			continue
		}
		bySlug, err := s.projectIDs(ctx, f.Values)
		if err != nil {
			return nil, false, nil, err
		}
		for _, slug := range f.Values {
			if _, ok := bySlug[slug]; !ok {
				return nil, false, nil, &search.Error{Pos: f.Pos, Msg: fmt.Sprintf("unknown project %q", slug)}
			}
		}
		if f.Negate {
			for _, id := range bySlug {
				excl[id] = true
			}
			continue
		}
		next := map[int64]bool{}
		for _, id := range bySlug {
			if !known || set[id] {
				next[id] = true
			}
		}
		known, set = true, next
	}
	for id := range set {
		if !excl[id] {
			ids = append(ids, id)
		}
	}
	if !known {
		for id := range excl {
			excluded = append(excluded, id)
		}
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
	sort.Slice(excluded, func(a, b int) bool { return excluded[a] < excluded[b] })
	return ids, known, excluded, nil
}

func (s *Searcher) projectIDs(ctx context.Context, slugs []string) (map[string]int64, error) {
	args := make([]any, len(slugs))
	for i, v := range slugs {
		args[i] = v
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, slug FROM projects WHERE slug IN (`+placeholders(len(slugs))+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("search: resolve projects: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id int64
		var slug string
		if err := rows.Scan(&id, &slug); err != nil {
			return nil, err
		}
		out[slug] = id
	}
	return out, rows.Err()
}

// compile builds the FROM and WHERE of q.
func (s *Searcher) compile(ctx context.Context, q search.Query) (*compiled, error) {
	c := &compiled{from: "issues AS i"}

	// Free text: long terms through FTS (which then drives the join), short ones with LIKE.
	var long []string
	var short []string
	for _, t := range q.Text {
		if utf8.RuneCountInString(t) >= minTrigram {
			long = append(long, t)
		} else {
			short = append(short, t)
		}
	}
	if len(long) > 0 {
		// CROSS JOIN fixes the order: FTS hits first, then the issue by primary key.
		c.from = "issues_fts CROSS JOIN issues AS i ON i.id = issues_fts.rowid"
		c.add("issues_fts MATCH ?", ftsQuery(long))
	}
	for _, t := range short {
		p := likePattern(t)
		c.add(`(i.title LIKE ? ESCAPE '\' OR i.culprit LIKE ? ESCAPE '\')`, p, p)
	}

	// Projects.
	pids, known, excluded, err := s.projects(ctx, q)
	if err != nil {
		return nil, err
	}
	tagProjects, tagProjectArgs := "IN (SELECT id FROM projects)", []any(nil)
	switch {
	case known && len(pids) == 0:
		c.empty = true
		return c, nil
	case known:
		cond, args := eqOrIn("i.project_id", pids, false)
		c.add(cond, args...)
		tc, ta := eqOrIn("", pids, false)
		tagProjects, tagProjectArgs = strings.TrimSpace(tc), ta
	case len(excluded) > 0:
		cond, args := eqOrIn("i.project_id", excluded, true)
		c.add(cond, args...)
	}

	// Status: the intersection of what every is: term allows, as one equality (or IN) the issue
	// indexes can range over; the rest as extra conditions.
	mask := stAll
	var extra []string
	for _, f := range q.Filters {
		if f.Kind != search.KindIs {
			continue
		}
		m, cond := isFilter(f)
		mask &= m
		if cond != "" {
			extra = append(extra, cond)
		}
	}
	if mask == 0 {
		c.empty = true
		return c, nil
	}
	if mask != stAll {
		var names []string
		for _, sn := range statusNames {
			if mask&sn.bit != 0 {
				names = append(names, sn.name)
			}
		}
		cond, args := eqOrIn("i.status", names, false)
		c.add(cond, args...)
	}
	for _, e := range extra {
		c.add(e)
	}

	// Time and count filters are checked on the rows the index ranges select. Unless the column is the
	// sort column (then the sort index ranges over it), its comparison gets SQLite's unary +, so the
	// planner cannot trade the in-order index walk, which stops after LIMIT rows, for a range on another
	// index followed by a sort of every match.
	residual := func(col string) string {
		if col == sortColumn[q.Sort] {
			return col
		}
		return "+" + col
	}
	now := s.clock.Now().UnixMilli()
	for _, f := range q.Filters {
		switch f.Kind {
		case search.KindLevel:
			cond, args := eqOrIn("i.level", f.Values, f.Negate)
			c.add(cond, args...)
		case search.KindAssigned:
			cond, args, err := assignedCond(f, q.Viewer)
			if err != nil {
				return nil, err
			}
			c.add(cond, args...)
		case search.KindTag:
			vc, va := eqOrIn("v.value", f.Values, false)
			sub := "SELECT v.issue_id FROM issue_tag_values AS v WHERE v.project_id " + tagProjects +
				" AND v.key = ? AND " + vc
			args := append(append(append([]any{}, tagProjectArgs...), f.Key), va...)
			if f.Negate {
				c.add("i.id NOT IN ("+sub+")", args...)
			} else {
				c.add("i.id IN ("+sub+")", args...)
			}
		case search.KindTime:
			col := "i.first_seen"
			if f.Key == search.KeyLastSeen {
				col = "i.last_seen"
			}
			col = residual(col)
			var cond string
			var args []any
			switch {
			case f.Ago > 0:
				cond, args = col+" "+string(f.Op)+" ?", []any{now - f.Ago.Milliseconds()}
			case f.Op == search.OpOn:
				day := f.At.UnixMilli()
				cond, args = "("+col+" >= ? AND "+col+" < ?)", []any{day, day + 24*3600*1000}
			default:
				cond, args = col+" "+string(f.Op)+" ?", []any{f.At.UnixMilli()}
			}
			if f.Negate {
				cond = "NOT (" + cond + ")"
			}
			c.add(cond, args...)
		case search.KindNumber:
			col := "i.times_seen"
			if f.Key == search.KeyUsers {
				col = "i.user_count"
			}
			col = residual(col)
			cond := col + " " + string(f.Op) + " ?"
			if f.Negate {
				cond = "NOT (" + cond + ")"
			}
			c.add(cond, f.Number)
		}
	}
	return c, nil
}

func assignedCond(f search.Filter, viewer int64) (string, []any, error) {
	var ids []int64
	none := false
	for _, v := range f.Values {
		switch v {
		case "me":
			if viewer <= 0 {
				return "", nil, &search.Error{Pos: f.Pos, Msg: "assigned:me needs a signed-in user"}
			}
			ids = append(ids, viewer)
		case "none":
			none = true
		default:
			n, _ := strconv.ParseInt(v, 10, 64)
			ids = append(ids, n)
		}
	}
	var parts []string
	var args []any
	if len(ids) > 0 {
		cond, a := eqOrIn("i.assignee_user_id", ids, false)
		parts, args = append(parts, cond), a
	}
	if none {
		parts = append(parts, "i.assignee_user_id IS NULL")
	}
	expr := strings.Join(parts, " OR ")
	if len(parts) > 1 {
		expr = "(" + expr + ")"
	}
	if f.Negate {
		// NULL-safe: an unassigned issue is "not assigned to 42".
		expr = "ifnull(" + expr + ", 0) = 0"
	}
	return expr, args, nil
}

// listSQL is the page query of q (cursor applied, limit+1 rows to see whether there is a next page).
func (s *Searcher) listSQL(ctx context.Context, q search.Query, page search.Page) (string, []any, int, bool, error) {
	limit, err := page.EffectiveLimit()
	if err != nil {
		return "", nil, 0, false, err
	}
	col := sortColumn[q.Sort]
	c, err := s.compile(ctx, q)
	if err != nil || c.empty {
		return "", nil, 0, c != nil && c.empty, err
	}
	if page.Cursor != "" {
		cur, err := search.DecodeCursor(q, page.Cursor)
		if err != nil {
			return "", nil, 0, false, err
		}
		c.add("("+col+", i.id) < (?, ?)", cur.Value, cur.ID)
	}
	sqlText := "SELECT " + issueColumns + " FROM " + c.from + c.whereSQL() +
		" ORDER BY " + col + " DESC, i.id DESC LIMIT ?"
	return sqlText, append(c.args, limit+1), limit, false, nil
}

// Run implements search.Searcher.
func (s *Searcher) Run(ctx context.Context, q search.Query, page search.Page) (search.Result, error) {
	if err := normSort(&q); err != nil {
		return search.Result{}, err
	}
	sqlText, args, limit, empty, err := s.listSQL(ctx, q, page)
	if err != nil || empty {
		return search.Result{}, err
	}
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return search.Result{}, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	var res search.Result
	for rows.Next() {
		var i search.Issue
		if err := rows.Scan(&i.ID, &i.ProjectID, &i.ShortID, &i.Title, &i.Culprit, &i.Level, &i.Status,
			&i.Regressed, &i.Snoozed, &i.FirstSeen, &i.LastSeen, &i.TimesSeen, &i.UserCount, &i.AssigneeUserID); err != nil {
			return search.Result{}, fmt.Errorf("search: scan: %w", err)
		}
		res.Issues = append(res.Issues, i)
	}
	if err := rows.Err(); err != nil {
		return search.Result{}, fmt.Errorf("search: %w", err)
	}
	if len(res.Issues) > limit {
		res.Issues = res.Issues[:limit]
		last := res.Issues[limit-1]
		res.NextCursor = search.EncodeCursor(q, sortValue(q.Sort, last), last.ID)
	}
	if err := s.fillSlugs(ctx, res.Issues); err != nil {
		return search.Result{}, err
	}
	return res, nil
}

// normSort replaces q.Sort by its canonical name ("" and Sentry's aliases included).
func normSort(q *search.Query) error {
	srt, err := search.ParseSort(string(q.Sort))
	if err != nil {
		return err
	}
	q.Sort = srt
	return nil
}

func sortValue(srt search.Sort, i search.Issue) int64 {
	switch srt {
	case search.SortFirstSeen:
		return i.FirstSeen
	case search.SortTimesSeen:
		return i.TimesSeen
	case search.SortUsers:
		return i.UserCount
	}
	return i.LastSeen
}

func (s *Searcher) fillSlugs(ctx context.Context, issues []search.Issue) error {
	if len(issues) == 0 {
		return nil
	}
	seen := map[int64]bool{}
	var ids []int64
	for _, i := range issues {
		if !seen[i.ProjectID] {
			seen[i.ProjectID] = true
			ids = append(ids, i.ProjectID)
		}
	}
	cond, args := eqOrIn("id", ids, false)
	rows, err := s.db.QueryContext(ctx, "SELECT id, slug FROM projects WHERE "+cond, args...)
	if err != nil {
		return fmt.Errorf("search: project slugs: %w", err)
	}
	defer rows.Close()
	slugs := map[int64]string{}
	for rows.Next() {
		var id int64
		var slug string
		if err := rows.Scan(&id, &slug); err != nil {
			return err
		}
		slugs[id] = slug
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for k := range issues {
		issues[k].ProjectSlug = slugs[issues[k].ProjectID]
	}
	return nil
}

// countsSQL is the status-tab query of q.
func (s *Searcher) countsSQL(ctx context.Context, q search.Query) (string, []any, bool, error) {
	c, err := s.compile(ctx, q.WithoutStatus())
	if err != nil || c.empty {
		return "", nil, c != nil && c.empty, err
	}
	return "SELECT i.status, count(*), sum(i.regressed_at IS NOT NULL), sum(" + snoozedExpr + ") FROM " +
		c.from + c.whereSQL() + " GROUP BY i.status", c.args, false, nil
}

// StatusCounts implements search.Searcher.
func (s *Searcher) StatusCounts(ctx context.Context, q search.Query) (search.StatusCounts, error) {
	var out search.StatusCounts
	sqlText, args, empty, err := s.countsSQL(ctx, q)
	if err != nil || empty {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return out, fmt.Errorf("search: status counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n, regressed, snoozed int64
		if err := rows.Scan(&status, &n, &regressed, &snoozed); err != nil {
			return out, err
		}
		switch status {
		case "unresolved":
			out.Unresolved, out.Regressed = n, regressed
		case "resolved":
			out.Resolved = n
		case "ignored":
			out.Ignored, out.Snoozed = n, snoozed
		}
	}
	return out, rows.Err()
}

func facetDefaults(o search.FacetOptions) search.FacetOptions {
	if o.Top <= 0 {
		o.Top = search.DefaultFacetValues
	}
	if o.MaxIssues <= 0 {
		o.MaxIssues = search.DefaultFacetIssues
	}
	o.MaxIssues = min(o.MaxIssues, search.MaxFacetIssues)
	return o
}

// queryFacetsSQL aggregates the tag values of the first MaxIssues issues of q.
func (s *Searcher) queryFacetsSQL(ctx context.Context, q search.Query, o search.FacetOptions) (string, []any, bool, error) {
	if err := normSort(&q); err != nil {
		return "", nil, false, err
	}
	col := sortColumn[q.Sort]
	c, err := s.compile(ctx, q)
	if err != nil || c.empty {
		return "", nil, c != nil && c.empty, err
	}
	sqlText := "SELECT v.key, v.value, sum(v.times_seen) FROM issue_tag_values AS v WHERE v.issue_id IN (SELECT i.id FROM " +
		c.from + c.whereSQL() + " ORDER BY " + col + " DESC, i.id DESC LIMIT ?)"
	args := append(c.args, o.MaxIssues)
	if len(o.Keys) > 0 {
		kc, ka := eqOrIn("v.key", o.Keys, false)
		sqlText += " AND " + kc
		args = append(args, ka...)
	}
	return sqlText + " GROUP BY v.key, v.value", args, false, nil
}

// QueryFacets implements search.Searcher.
func (s *Searcher) QueryFacets(ctx context.Context, q search.Query, opts search.FacetOptions) ([]search.Facet, error) {
	o := facetDefaults(opts)
	sqlText, args, empty, err := s.queryFacetsSQL(ctx, q, o)
	if err != nil || empty {
		return nil, err
	}
	return s.facets(ctx, sqlText, args, o.Top)
}

// IssueFacets implements search.Searcher.
func (s *Searcher) IssueFacets(ctx context.Context, issueID int64, opts search.FacetOptions) ([]search.Facet, error) {
	o := facetDefaults(opts)
	sqlText, args := issueFacetsSQL(issueID, o)
	return s.facets(ctx, sqlText, args, o.Top)
}

func issueFacetsSQL(issueID int64, o search.FacetOptions) (string, []any) {
	sqlText := "SELECT key, value, times_seen FROM issue_tag_values WHERE issue_id = ?"
	args := []any{issueID}
	if len(o.Keys) > 0 {
		kc, ka := eqOrIn("key", o.Keys, false)
		sqlText += " AND " + kc
		args = append(args, ka...)
	}
	return sqlText, args
}

// facets reads (key, value, count) rows and keeps the top values of each key. Total counts every value
// of the key, so the percentages of the kept values may add up to less than 100.
func (s *Searcher) facets(ctx context.Context, sqlText string, args []any, top int) ([]search.Facet, error) {
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("search: facets: %w", err)
	}
	defer rows.Close()
	byKey := map[string]*search.Facet{}
	for rows.Next() {
		var key, value string
		var n sql.NullInt64
		if err := rows.Scan(&key, &value, &n); err != nil {
			return nil, err
		}
		f := byKey[key]
		if f == nil {
			f = &search.Facet{Key: key}
			byKey[key] = f
		}
		f.Total += n.Int64
		f.Values = append(f.Values, search.FacetValue{Value: value, Count: n.Int64})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]search.Facet, 0, len(byKey))
	for _, f := range byKey {
		sort.Slice(f.Values, func(a, b int) bool {
			if f.Values[a].Count != f.Values[b].Count {
				return f.Values[a].Count > f.Values[b].Count
			}
			return f.Values[a].Value < f.Values[b].Value
		})
		if len(f.Values) > top {
			f.Values = f.Values[:top]
		}
		for k := range f.Values {
			if f.Total > 0 {
				f.Values[k].Percent = float64(f.Values[k].Count) * 100 / float64(f.Total)
			}
		}
		out = append(out, *f)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Key < out[b].Key })
	return out, nil
}
