package search

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Query is a parsed search. Parse fills Text, Filters and Sort (always SortLastSeen); the caller sets
// Sort from the request, and ProjectIDs and Viewer from the authenticated session.
type Query struct {
	// Text terms; each must be a substring of the issue's title or culprit (case-insensitive).
	Text []string
	// Filters, ANDed, in query order.
	Filters []Filter
	// Sort order of the results (always descending, ties by id descending).
	Sort Sort

	// ProjectIDs limits the search to these projects (the caller's scope, e.g. the project page or the
	// projects a token may read). nil = all projects; a non-nil empty slice matches nothing.
	ProjectIDs []int64
	// Viewer is the authenticated user's id, used by assigned:me. 0 = none (assigned:me is an error).
	Viewer int64
}

// Kind is what a filter compares.
type Kind int

// Filter kinds.
const (
	KindIs       Kind = iota + 1 // is:
	KindAssigned                 // assigned:
	KindLevel                    // level:
	KindProject                  // project:
	KindTag                      // release:, environment:, any other key
	KindTime                     // first-seen:, last-seen:
	KindNumber                   // times-seen:, users:
)

// Canonical keys of the built-in filters.
const (
	KeyIs          = "is"
	KeyAssigned    = "assigned"
	KeyLevel       = "level"
	KeyProject     = "project"
	KeyRelease     = "release"
	KeyEnvironment = "environment"
	KeyFirstSeen   = "first-seen"
	KeyLastSeen    = "last-seen"
	KeyTimesSeen   = "times-seen"
	KeyUsers       = "users"
)

// Op compares a time or a number.
type Op string

// Comparison operators. OpOn is a bare date: the whole UTC day.
const (
	OpGT  Op = ">"
	OpGTE Op = ">="
	OpLT  Op = "<"
	OpLTE Op = "<="
	OpEQ  Op = "="
	OpOn  Op = "on"
)

// Filter is one key:value term.
type Filter struct {
	Kind   Kind
	Key    string // canonical key (KeyIs, …) or the tag key
	Negate bool
	Pos    int // rune offset of the term in the query (of the '!' when negated)

	// Values for KindIs, KindAssigned, KindLevel, KindProject and KindTag: any of them matches (OR).
	// is: and level: values are lower case; assigned: values are "me", "none" or a user id.
	Values []string

	// KindTime: Op with either At (absolute) or Ago (relative to now: "-24h" is OpGTE with Ago 24h,
	// "+24h" is OpLT with Ago 24h). OpOn uses At (midnight UTC) and covers [At, At+24h).
	// KindNumber: Op (never OpOn) with Number.
	Op     Op
	At     time.Time
	Ago    time.Duration
	Number int64

	raw string // the value as written, for String()
}

// Sort is the order of the results.
type Sort string

// Sorts.
const (
	SortLastSeen  Sort = "last_seen" // default ("date" in Sentry)
	SortFirstSeen Sort = "first_seen"
	SortTimesSeen Sort = "times_seen"
	SortUsers     Sort = "users"
)

// ParseSort reads a sort name; "" is SortLastSeen. Sentry's names date, new, freq and user are accepted.
func ParseSort(s string) (Sort, error) {
	switch s {
	case "", "last_seen", "date":
		return SortLastSeen, nil
	case "first_seen", "new":
		return SortFirstSeen, nil
	case "times_seen", "freq":
		return SortTimesSeen, nil
	case "users", "user":
		return SortUsers, nil
	}
	return "", &Error{Pos: -1, Msg: fmt.Sprintf("unknown sort %q", s),
		Expected: []string{string(SortLastSeen), string(SortFirstSeen), string(SortTimesSeen), string(SortUsers)}}
}

// ErrInvalidQuery is wrapped by every *Error: the query (or its cursor) is the caller's mistake.
var ErrInvalidQuery = errors.New("invalid search query")

// Error is a problem with a query, at a rune position (-1 = not tied to a position).
type Error struct {
	Pos      int
	Msg      string
	Expected []string // what would have been valid here, if a short list
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("search: ")
	if e.Pos >= 0 {
		fmt.Fprintf(&b, "at position %d: ", e.Pos)
	}
	b.WriteString(e.Msg)
	if len(e.Expected) > 0 {
		b.WriteString("; expected ")
		if len(e.Expected) == 1 {
			b.WriteString(e.Expected[0])
		} else {
			b.WriteString("one of ")
			b.WriteString(strings.Join(e.Expected, ", "))
		}
	}
	return b.String()
}

// Unwrap makes errors.Is(err, ErrInvalidQuery) true.
func (e *Error) Unwrap() error { return ErrInvalidQuery }

// String is the canonical form of the parsed terms (text first, then filters in order). Parsing it
// gives the same Text and Filters back. Sort, ProjectIDs and Viewer are not part of it.
func (q Query) String() string {
	var parts []string
	for _, t := range q.Text {
		parts = append(parts, quoteText(t))
	}
	for _, f := range q.Filters {
		parts = append(parts, f.String())
	}
	return strings.Join(parts, " ")
}

// String is the canonical form of one filter.
func (f Filter) String() string {
	var b strings.Builder
	if f.Negate {
		b.WriteByte('!')
	}
	b.WriteString(f.Key)
	b.WriteByte(':')
	switch f.Kind {
	case KindTime, KindNumber:
		b.WriteString(f.raw)
	default:
		if len(f.Values) == 1 {
			b.WriteString(quoteValue(f.Values[0]))
		} else {
			b.WriteByte('[')
			for i, v := range f.Values {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(quoteValue(v))
			}
			b.WriteByte(']')
		}
	}
	return b.String()
}

func needsQuote(s string, text bool) bool {
	if s == "" {
		return true
	}
	if strings.ContainsAny(s, " \t\r\n\"") {
		return true
	}
	if text {
		// A bare word that would parse as a filter or a negation must be quoted.
		if s[0] == '!' {
			return true
		}
		if k, v, ok := splitKeyValue([]rune(s)); ok && !looksLikeText(k, v) {
			return true
		}
		return false
	}
	return s[0] == '[' || strings.ContainsAny(s, ",]")
}

func quoteText(s string) string {
	if needsQuote(s, true) {
		return quote(s)
	}
	return s
}

// quote wraps s in double quotes, escaping \ and " (the only escapes the parser reads).
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func quoteValue(s string) string {
	if needsQuote(s, false) {
		return quote(s)
	}
	return s
}
