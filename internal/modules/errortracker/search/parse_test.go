package search

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseValid(t *testing.T) {
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		q       string
		text    []string
		filters []Filter
	}{
		{q: "", text: nil},
		{q: "   ", text: nil},
		{q: "TypeError", text: []string{"TypeError"}},
		{q: `TypeError "cannot read property"`, text: []string{"TypeError", "cannot read property"}},
		{q: `"say \"hi\" \\ there"`, text: []string{`say "hi" \ there`}},
		{q: "TypeError: views.py", text: []string{"TypeError:", "views.py"}},
		{q: "http://shop.example/cart", text: []string{"http://shop.example/cart"}},
		{q: "ä€x", text: []string{"ä€x"}},
		{q: "is:unresolved", filters: []Filter{{Kind: KindIs, Key: "is", Values: []string{"unresolved"}}}},
		{q: "is:Archived", filters: []Filter{{Kind: KindIs, Key: "is", Values: []string{"ignored"}}}},
		{q: "!is:[resolved, ignored,resolved]", filters: []Filter{{Kind: KindIs, Key: "is", Negate: true, Values: []string{"resolved", "ignored"}}}},
		{q: "is:regressed is:assigned", filters: []Filter{
			{Kind: KindIs, Key: "is", Values: []string{"regressed"}},
			{Kind: KindIs, Key: "is", Pos: 13, Values: []string{"assigned"}}}},
		{q: "assigned:me", filters: []Filter{{Kind: KindAssigned, Key: "assigned", Values: []string{"me"}}}},
		{q: "assigned_to:[42,none,ME]", filters: []Filter{{Kind: KindAssigned, Key: "assigned", Values: []string{"42", "none", "me"}}}},
		{q: "level:ERROR", filters: []Filter{{Kind: KindLevel, Key: "level", Values: []string{"error"}}}},
		{q: "project:[web-shop,billing-api]", filters: []Filter{{Kind: KindProject, Key: "project", Values: []string{"web-shop", "billing-api"}}}},
		{q: "release:web-shop@1.4.2+9f8e", filters: []Filter{{Kind: KindTag, Key: "release", Values: []string{"web-shop@1.4.2+9f8e"}}}},
		{q: `environment:"prod eu"`, filters: []Filter{{Kind: KindTag, Key: "environment", Values: []string{"prod eu"}}}},
		{q: "browser.name:Chrome", filters: []Filter{{Kind: KindTag, Key: "browser.name", Values: []string{"Chrome"}}}},
		{q: `!url:[/cart,"/a b"]`, filters: []Filter{{Kind: KindTag, Key: "url", Negate: true, Values: []string{"/cart", "/a b"}}}},
		{q: "first-seen:-24h", filters: []Filter{{Kind: KindTime, Key: "first-seen", Op: OpGTE, Ago: 24 * time.Hour, raw: "-24h"}}},
		{q: "lastSeen:+2w", filters: []Filter{{Kind: KindTime, Key: "last-seen", Op: OpLT, Ago: 14 * 24 * time.Hour, raw: "+2w"}}},
		{q: "first_seen:>2026-11-01", filters: []Filter{{Kind: KindTime, Key: "first-seen", Op: OpGT, At: day, raw: ">2026-11-01"}}},
		{q: "last-seen:2026-11-01", filters: []Filter{{Kind: KindTime, Key: "last-seen", Op: OpOn, At: day, raw: "2026-11-01"}}},
		{q: "last-seen:<=2026-11-01T02:00:00+02:00", filters: []Filter{{Kind: KindTime, Key: "last-seen", Op: OpLTE, At: day, raw: "<=2026-11-01T02:00:00+02:00"}}},
		{q: "times-seen:>100", filters: []Filter{{Kind: KindNumber, Key: "times-seen", Op: OpGT, Number: 100, raw: ">100"}}},
		{q: "timesSeen:1k", filters: []Filter{{Kind: KindNumber, Key: "times-seen", Op: OpEQ, Number: 1000, raw: "1k"}}},
		{q: "!users:<=10", filters: []Filter{{Kind: KindNumber, Key: "users", Negate: true, Op: OpLTE, Number: 10, raw: "<=10"}}},
		{q: "cart level:error add_item", text: []string{"cart", "add_item"},
			filters: []Filter{{Kind: KindLevel, Key: "level", Pos: 5, Values: []string{"error"}}}},
	}
	for _, c := range cases {
		t.Run(c.q, func(t *testing.T) {
			got, err := Parse(c.q)
			if err != nil {
				t.Fatalf("Parse(%q): %v", c.q, err)
			}
			if !reflect.DeepEqual(got.Text, c.text) {
				t.Errorf("Text = %q, want %q", got.Text, c.text)
			}
			if !reflect.DeepEqual(got.Filters, c.filters) {
				t.Errorf("Filters = %+v\nwant      %+v", got.Filters, c.filters)
			}
			if got.Sort != SortLastSeen {
				t.Errorf("Sort = %q", got.Sort)
			}
			// The canonical form parses back to the same terms.
			again, err := Parse(got.String())
			if err != nil {
				t.Fatalf("Parse(String() = %q): %v", got.String(), err)
			}
			if !reflect.DeepEqual(again.Text, got.Text) || !sameFilters(again.Filters, got.Filters) {
				t.Errorf("round trip of %q via %q: %+v %+v", c.q, got.String(), again.Text, again.Filters)
			}
		})
	}
}

func sameFilters(a, b []Filter) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		x.Pos, y.Pos = 0, 0
		if !reflect.DeepEqual(x, y) {
			return false
		}
	}
	return true
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		q    string
		pos  int
		want string // substring of the message
	}{
		{`"unterminated`, 0, `unterminated quote; expected a closing "`},
		{`foo "bar`, 4, "unterminated quote"},
		{`"x"y`, 3, "unexpected character after closing quote; expected a space"},
		{`""`, 0, "empty quoted text"},
		{`!`, 1, "nothing after '!'; expected key:value"},
		{`! level:error`, 1, "nothing after '!'"},
		{`!TypeError`, 0, "'!' negates filters only, not text"},
		{`!"x"`, 0, "'!' negates filters only"},
		{`level:`, 6, `missing value after "level:"; expected a value`},
		{`level:loud`, 6, `unknown level "loud"; expected one of fatal, error, warning, info, debug`},
		{`is:open`, 3, `unknown is: value "open"; expected one of unresolved, resolved, ignored, regressed, snoozed, assigned, unassigned`},
		{`is:[resolved,open]`, 13, `unknown is: value "open"`},
		{`is:[]`, 4, `empty list after "is:"`},
		{`is:[resolved`, 3, `unclosed list; expected ']'`},
		{`is:[resolved,]`, 13, `empty value in list`},
		{`is:[resolved ignored]`, 13, `unexpected character in list; expected one of ',', ']'`},
		{`is:[resolved]x`, 13, `unexpected character after ']'`},
		{`browser:Chr"ome`, 11, `quote inside a bare value`},
		{`browser:"Chrome"x`, 16, `unexpected character after value`},
		{`assigned:bob`, 9, `assigned: "bob" is not a user; expected one of me, none, a user id`},
		{`assigned:-3`, 9, `is not a user`},
		{`first-seen:yesterday`, 11, `first-seen: "yesterday" is not a date or time`},
		{`first-seen:-24x`, 11, `first-seen: "-24x" is not a relative time`},
		{`first-seen:-0h`, 11, `is not a relative time`},
		{`last-seen:=2026-11-01`, 10, `'=' is not supported for times`},
		{`last-seen:>`, 11, `missing date after ">"`},
		{`last-seen:2026-11-01T10:00:00`, 10, `a time needs an operator`},
		{`last-seen:[-1h,-2h]`, 10, `last-seen: does not take a list`},
		{`times-seen:lots`, 11, `times-seen: "lots" is not a count; expected an optional >, >=, <, <=, = and a whole number`},
		{`users:>-5`, 6, `is not a count`},
		{`users:[1,2]`, 6, `does not take a list`},
		{strings.Repeat("a ", 41), 80, `too many terms (at most 40)`},
		{strings.Repeat("x", 2001), 2000, `longer than 2000 characters`},
		{"browser:" + strings.Repeat("v", 201), 8, `value longer than 200 characters`},
	}
	for _, c := range cases {
		name := c.q
		if len(name) > 40 {
			name = name[:40]
		}
		t.Run(name, func(t *testing.T) {
			_, err := Parse(c.q)
			var qe *Error
			if !errors.As(err, &qe) {
				t.Fatalf("Parse(%q) err = %v, want *Error", c.q, err)
			}
			if !errors.Is(err, ErrInvalidQuery) {
				t.Errorf("not ErrInvalidQuery")
			}
			if qe.Pos != c.pos {
				t.Errorf("Pos = %d, want %d (%v)", qe.Pos, c.pos, err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not contain %q", err.Error(), c.want)
			}
		})
	}
}

func TestErrorFormat(t *testing.T) {
	_, err := Parse("level:loud")
	want := `search: at position 6: unknown level "loud"; expected one of fatal, error, warning, info, debug`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v\nwant  %s", err, want)
	}
}

func TestParseSort(t *testing.T) {
	for in, want := range map[string]Sort{"": SortLastSeen, "date": SortLastSeen, "new": SortFirstSeen,
		"first_seen": SortFirstSeen, "freq": SortTimesSeen, "times_seen": SortTimesSeen, "user": SortUsers, "users": SortUsers} {
		got, err := ParseSort(in)
		if err != nil || got != want {
			t.Errorf("ParseSort(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseSort("priority"); !errors.Is(err, ErrInvalidQuery) {
		t.Errorf("ParseSort(priority) err = %v", err)
	}
}

func TestStringQuotesAmbiguousText(t *testing.T) {
	q := Query{Text: []string{"a:b", "!x", "two words", "TypeError:"}}
	got := q.String()
	want := `"a:b" "!x" "two words" TypeError:`
	if got != want {
		t.Fatalf("String() = %s, want %s", got, want)
	}
	back, err := Parse(got)
	if err != nil || !reflect.DeepEqual(back.Text, q.Text) || len(back.Filters) != 0 {
		t.Fatalf("Parse(%s) = %+v, %v", got, back, err)
	}
}

func TestCursor(t *testing.T) {
	q, _ := Parse("is:unresolved")
	c := EncodeCursor(q, 1234, 56)
	got, err := DecodeCursor(q, c)
	if err != nil || got.Value != 1234 || got.ID != 56 || got.Sort != SortLastSeen {
		t.Fatalf("DecodeCursor = %+v, %v", got, err)
	}
	other, _ := Parse("is:resolved")
	if _, err := DecodeCursor(other, c); !errors.Is(err, ErrInvalidQuery) {
		t.Errorf("cursor of another query accepted: %v", err)
	}
	q2 := q
	q2.Sort = SortUsers
	if _, err := DecodeCursor(q2, c); !errors.Is(err, ErrInvalidQuery) {
		t.Errorf("cursor of another sort accepted: %v", err)
	}
	for _, bad := range []string{"%%%", "bm90IGpzb24", "e30"} {
		if _, err := DecodeCursor(q, bad); !errors.Is(err, ErrInvalidQuery) {
			t.Errorf("DecodeCursor(%q) err = %v", bad, err)
		}
	}
}

func TestWithoutStatus(t *testing.T) {
	q, _ := Parse("is:unresolved is:[resolved,assigned] is:unassigned level:error !is:regressed")
	got := q.WithoutStatus().String()
	if want := "is:[resolved,assigned] is:unassigned level:error"; got != want {
		t.Fatalf("WithoutStatus = %q, want %q", got, want)
	}
}

func TestPageLimit(t *testing.T) {
	for in, want := range map[int]int{0: DefaultLimit, 1: 1, 100: 100} {
		if got, err := (Page{Limit: in}).EffectiveLimit(); err != nil || got != want {
			t.Errorf("EffectiveLimit(%d) = %d, %v", in, got, err)
		}
	}
	for _, in := range []int{-1, 101} {
		if _, err := (Page{Limit: in}).EffectiveLimit(); !errors.Is(err, ErrInvalidQuery) {
			t.Errorf("EffectiveLimit(%d) err = %v", in, err)
		}
	}
}
