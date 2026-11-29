package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/registry"
)

// Searcher runs parsed queries against one database engine (CLAUDE.md rule 5: search is a per-engine
// adapter). Every method only reads; the SQLite adapter uses the read pool.
type Searcher interface {
	// Run returns one page of issues matching q, in q.Sort order.
	Run(ctx context.Context, q Query, page Page) (Result, error)
	// StatusCounts counts the issues matching q for each status tab, ignoring q's status terms
	// (is:unresolved|resolved|ignored|regressed|snoozed); is:assigned and is:unassigned still apply.
	StatusCounts(ctx context.Context, q Query) (StatusCounts, error)
	// QueryFacets returns the top tag values over the issues matching q (at most opts.MaxIssues of
	// them, the first ones in q.Sort order).
	QueryFacets(ctx context.Context, q Query, opts FacetOptions) ([]Facet, error)
	// IssueFacets returns the top tag values of one issue.
	IssueFacets(ctx context.Context, issueID int64, opts FacetOptions) ([]Facet, error)
}

// Config is what a Searcher factory gets. DB is the engine handle (for SQLite *db.DB).
type Config struct {
	DB    any
	Clock clock.Clock // nil = clock.System
}

// Drivers holds the Searcher adapters by engine name. wire.go:
//
//	import _ "github.com/ketanip/telltale/internal/modules/errortracker/search/sqlitesearch"
//	s, err := search.Drivers.Open(db.Engine, search.Config{DB: d, Clock: clk})
var Drivers = registry.New[Searcher, Config]("issue search")

// Page limits.
const (
	DefaultLimit = 25
	MaxLimit     = 100
)

// Page selects one page: Cursor is Result.NextCursor of the previous page ("" = first page).
type Page struct {
	Limit  int // 0 = DefaultLimit; more than MaxLimit is an error
	Cursor string
}

// EffectiveLimit validates Limit and applies the default.
func (p Page) EffectiveLimit() (int, error) {
	switch {
	case p.Limit == 0:
		return DefaultLimit, nil
	case p.Limit < 0 || p.Limit > MaxLimit:
		return 0, &Error{Pos: -1, Msg: fmt.Sprintf("limit %d out of range", p.Limit), Expected: []string{fmt.Sprintf("1 to %d", MaxLimit)}}
	}
	return p.Limit, nil
}

// Result is one page of issues.
type Result struct {
	Issues     []Issue
	NextCursor string // "" = no more pages
}

// Issue is one row of the issue list. Times are Unix milliseconds, UTC.
type Issue struct {
	ID             int64
	ProjectID      int64
	ProjectSlug    string
	ShortID        int64 // shown as ShortName()
	Title          string
	Culprit        string
	Level          string
	Status         string // unresolved | resolved | ignored
	Regressed      bool   // unresolved with regressed_at set
	Snoozed        bool   // ignored with a snooze condition
	FirstSeen      int64
	LastSeen       int64
	TimesSeen      int64
	UserCount      int64
	AssigneeUserID int64 // 0 = unassigned
}

// ShortName is the display id, e.g. WEB-SHOP-142.
func (i Issue) ShortName() string {
	return fmt.Sprintf("%s-%d", strings.ToUpper(i.ProjectSlug), i.ShortID)
}

// StatusCounts are the tab counts. Regressed is part of Unresolved; Snoozed is part of Ignored.
type StatusCounts struct {
	Unresolved int64
	Resolved   int64
	Ignored    int64
	Regressed  int64
	Snoozed    int64
}

// Facet limits.
const (
	DefaultFacetValues = 10
	DefaultFacetIssues = 1000
	MaxFacetIssues     = 10000
)

// FacetOptions selects the facets.
type FacetOptions struct {
	Keys      []string // tag keys; nil = every key
	Top       int      // values per key; 0 = DefaultFacetValues
	MaxIssues int      // QueryFacets only: issues aggregated; 0 = DefaultFacetIssues, at most MaxFacetIssues
}

// Facet is the value distribution of one tag key.
type Facet struct {
	Key    string
	Total  int64 // events with this key over the issues aggregated
	Values []FacetValue
}

// FacetValue is one value with its share of Total, in percent.
type FacetValue struct {
	Value   string
	Count   int64
	Percent float64
}

// StatusOnly reports whether an is: value restricts the status (the ones StatusCounts ignores).
func StatusOnly(isValue string) bool {
	switch isValue {
	case "unresolved", "resolved", "ignored", "regressed", "snoozed":
		return true
	}
	return false
}

// WithoutStatus returns q without its is: terms whose values are all status values (StatusOnly); a
// mixed is:[resolved,assigned] term is kept whole.
func (q Query) WithoutStatus() Query {
	out := q
	out.Filters = nil
	for _, f := range q.Filters {
		if f.Kind == KindIs {
			all := true
			for _, v := range f.Values {
				all = all && StatusOnly(v)
			}
			if all {
				continue
			}
		}
		out.Filters = append(out.Filters, f)
	}
	return out
}
