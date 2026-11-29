package search

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Limits that keep one query cheap to compile and run.
const (
	maxQueryRunes  = 2000
	maxTerms       = 40
	maxListValues  = 100
	maxValueRunes  = 200 // tag keys and values are stored truncated to 200 (schema spec 3.5)
	maxRelative    = 3650 * 24 * time.Hour
	maxNumberValue = int64(1) << 53
)

var isValues = []string{"unresolved", "resolved", "ignored", "regressed", "snoozed", "assigned", "unassigned"}

var levelValues = []string{"fatal", "error", "warning", "info", "debug"}

// keyAliases maps every accepted spelling of a built-in key to its canonical key.
var keyAliases = map[string]string{
	"is":          KeyIs,
	"assigned":    KeyAssigned,
	"assigned_to": KeyAssigned,
	"level":       KeyLevel,
	"project":     KeyProject,
	"release":     KeyRelease,
	"environment": KeyEnvironment,
	"first-seen":  KeyFirstSeen,
	"first_seen":  KeyFirstSeen,
	"firstSeen":   KeyFirstSeen,
	"last-seen":   KeyLastSeen,
	"last_seen":   KeyLastSeen,
	"lastSeen":    KeyLastSeen,
	"times-seen":  KeyTimesSeen,
	"times_seen":  KeyTimesSeen,
	"timesSeen":   KeyTimesSeen,
	"users":       KeyUsers,
}

func kindOf(key string) Kind {
	switch key {
	case KeyIs:
		return KindIs
	case KeyAssigned:
		return KindAssigned
	case KeyLevel:
		return KindLevel
	case KeyProject:
		return KindProject
	case KeyFirstSeen, KeyLastSeen:
		return KindTime
	case KeyTimesSeen, KeyUsers:
		return KindNumber
	}
	return KindTag
}

func isKeyRune(r rune) bool {
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '-')
}

// splitKeyValue splits a bare token at its first ':' when everything before it is a key.
func splitKeyValue(tok []rune) (key, value string, ok bool) {
	for i, r := range tok {
		if r == ':' {
			if i == 0 {
				return "", "", false
			}
			return string(tok[:i]), string(tok[i+1:]), true
		}
		if !isKeyRune(r) {
			return "", "", false
		}
	}
	return "", "", false
}

// looksLikeText says whether an unknown key with this value is meant as free text ("TypeError:",
// "http://host/path").
func looksLikeText(key, value string) bool {
	if _, known := keyAliases[key]; known {
		return false
	}
	return value == "" || strings.HasPrefix(value, "//")
}

type parser struct {
	src []rune
	pos int
}

func (p *parser) eof() bool  { return p.pos >= len(p.src) }
func (p *parser) peek() rune { return p.src[p.pos] }
func (p *parser) atSpace() bool {
	return p.eof() || unicode.IsSpace(p.peek())
}

func errAt(pos int, msg string, expected ...string) *Error {
	return &Error{Pos: pos, Msg: msg, Expected: expected}
}

// Parse reads a search query. The returned Query has Sort SortLastSeen and no scope; see Query.
func Parse(q string) (Query, error) {
	out := Query{Sort: SortLastSeen}
	p := &parser{src: []rune(q)}
	if len(p.src) > maxQueryRunes {
		return Query{}, errAt(maxQueryRunes, fmt.Sprintf("query is longer than %d characters", maxQueryRunes))
	}
	terms := 0
	for {
		for !p.eof() && unicode.IsSpace(p.peek()) {
			p.pos++
		}
		if p.eof() {
			break
		}
		if terms++; terms > maxTerms {
			return Query{}, errAt(p.pos, fmt.Sprintf("too many terms (at most %d)", maxTerms))
		}
		start := p.pos
		neg := false
		if p.peek() == '!' {
			neg = true
			p.pos++
			if p.atSpace() {
				return Query{}, errAt(p.pos, "nothing after '!'", "key:value")
			}
		}
		if p.peek() == '"' {
			if neg {
				return Query{}, errAt(start, "'!' negates filters only, not text", "key:value")
			}
			s, err := p.quoted()
			if err != nil {
				return Query{}, err
			}
			if !p.atSpace() {
				return Query{}, errAt(p.pos, "unexpected character after closing quote", "a space")
			}
			if strings.TrimSpace(s) == "" {
				return Query{}, errAt(start, "empty quoted text")
			}
			out.Text = append(out.Text, s)
			continue
		}
		// A key is a run of key characters followed by ':'.
		keyStart := p.pos
		for !p.eof() && isKeyRune(p.peek()) {
			p.pos++
		}
		if p.pos > keyStart && !p.eof() && p.peek() == ':' {
			key := string(p.src[keyStart:p.pos])
			colon := p.pos
			p.pos++
			// Unknown key + empty or "//…" value: free text.
			rest := p.pos
			for !p.atSpace() {
				p.pos++
			}
			if !neg && looksLikeText(key, string(p.src[rest:p.pos])) {
				out.Text = append(out.Text, string(p.src[keyStart:p.pos]))
				continue
			}
			p.pos = rest
			f, err := p.filter(key, start, colon, neg)
			if err != nil {
				return Query{}, err
			}
			out.Filters = append(out.Filters, f)
			continue
		}
		if neg {
			return Query{}, errAt(start, "'!' negates filters only, not text", "key:value")
		}
		p.pos = keyStart
		for !p.atSpace() {
			p.pos++
		}
		out.Text = append(out.Text, string(p.src[keyStart:p.pos]))
	}
	return out, nil
}

// quoted reads "..." with \" and \\ escapes; p.pos is at the opening quote.
func (p *parser) quoted() (string, error) {
	open := p.pos
	p.pos++
	var b strings.Builder
	for !p.eof() {
		r := p.peek()
		switch r {
		case '"':
			p.pos++
			return b.String(), nil
		case '\\':
			if p.pos+1 < len(p.src) && (p.src[p.pos+1] == '"' || p.src[p.pos+1] == '\\') {
				b.WriteRune(p.src[p.pos+1])
				p.pos += 2
				continue
			}
		}
		b.WriteRune(r)
		p.pos++
	}
	return "", errAt(open, "unterminated quote", `a closing "`)
}

// value reads one value: quoted, or bare up to a space (or, inside a list, up to ',' or ']').
func (p *parser) value(inList bool) (string, int, error) {
	start := p.pos
	if !p.eof() && p.peek() == '"' {
		s, err := p.quoted()
		return s, start, err
	}
	for !p.eof() {
		r := p.peek()
		if unicode.IsSpace(r) || (inList && (r == ',' || r == ']')) {
			break
		}
		if r == '"' {
			return "", p.pos, errAt(p.pos, "quote inside a bare value", "the whole value in quotes")
		}
		p.pos++
	}
	return string(p.src[start:p.pos]), start, nil
}

type item struct {
	s   string
	pos int
}

// values reads a single value or a [a,b,…] list.
func (p *parser) values(key string) ([]item, bool, error) {
	if !p.eof() && p.peek() == '[' {
		open := p.pos
		p.pos++
		var out []item
		for {
			for !p.eof() && p.peek() == ' ' {
				p.pos++
			}
			if p.eof() {
				return nil, true, errAt(open, "unclosed list", "']'")
			}
			if p.peek() == ']' && len(out) == 0 {
				return nil, true, errAt(p.pos, fmt.Sprintf("empty list after %q", key+":"), "a value")
			}
			s, at, err := p.value(true)
			if err != nil {
				return nil, true, err
			}
			if s == "" {
				return nil, true, errAt(at, "empty value in list", "a value")
			}
			out = append(out, item{s, at})
			if len(out) > maxListValues {
				return nil, true, errAt(at, fmt.Sprintf("too many values in one list (at most %d)", maxListValues))
			}
			for !p.eof() && p.peek() == ' ' {
				p.pos++
			}
			if p.eof() {
				return nil, true, errAt(open, "unclosed list", "']'")
			}
			switch p.peek() {
			case ',':
				p.pos++
				continue
			case ']':
				p.pos++
				if !p.atSpace() {
					return nil, true, errAt(p.pos, "unexpected character after ']'", "a space")
				}
				return out, true, nil
			default:
				return nil, true, errAt(p.pos, "unexpected character in list", "','", "']'")
			}
		}
	}
	s, at, err := p.value(false)
	if err != nil {
		return nil, false, err
	}
	if s == "" {
		return nil, false, errAt(at, fmt.Sprintf("missing value after %q", key+":"), "a value")
	}
	if !p.atSpace() {
		return nil, false, errAt(p.pos, "unexpected character after value", "a space")
	}
	return []item{{s, at}}, false, nil
}

func (p *parser) filter(rawKey string, start, colon int, neg bool) (Filter, error) {
	key, known := keyAliases[rawKey]
	if !known {
		key = rawKey
	}
	if len([]rune(key)) > maxValueRunes {
		return Filter{}, errAt(start, fmt.Sprintf("tag key longer than %d characters", maxValueRunes))
	}
	f := Filter{Kind: kindOf(key), Key: key, Negate: neg, Pos: start}
	valuePos := colon + 1
	items, isList, err := p.values(key)
	if err != nil {
		return Filter{}, err
	}
	if (f.Kind == KindTime || f.Kind == KindNumber) && isList {
		return Filter{}, errAt(valuePos, fmt.Sprintf("%s: does not take a list", key))
	}
	switch f.Kind {
	case KindIs:
		for _, it := range items {
			v := strings.ToLower(it.s)
			if v == "archived" {
				v = "ignored"
			}
			if !contains(isValues, v) {
				return Filter{}, errAt(it.pos, fmt.Sprintf("unknown is: value %q", it.s), isValues...)
			}
			f.Values = appendUnique(f.Values, v)
		}
	case KindLevel:
		for _, it := range items {
			v := strings.ToLower(it.s)
			if !contains(levelValues, v) {
				return Filter{}, errAt(it.pos, fmt.Sprintf("unknown level %q", it.s), levelValues...)
			}
			f.Values = appendUnique(f.Values, v)
		}
	case KindAssigned:
		for _, it := range items {
			v := strings.ToLower(it.s)
			if v != "me" && v != "none" {
				n, err := strconv.ParseInt(it.s, 10, 64)
				if err != nil || n <= 0 {
					return Filter{}, errAt(it.pos, fmt.Sprintf("assigned: %q is not a user", it.s), "me", "none", "a user id")
				}
				v = strconv.FormatInt(n, 10)
			}
			f.Values = appendUnique(f.Values, v)
		}
	case KindProject, KindTag:
		for _, it := range items {
			if len([]rune(it.s)) > maxValueRunes {
				return Filter{}, errAt(it.pos, fmt.Sprintf("value longer than %d characters", maxValueRunes))
			}
			f.Values = appendUnique(f.Values, it.s)
		}
	case KindTime:
		if err := parseTime(&f, items[0]); err != nil {
			return Filter{}, err
		}
	case KindNumber:
		if err := parseNumber(&f, items[0]); err != nil {
			return Filter{}, err
		}
	}
	return f, nil
}

// splitOp takes a leading comparison operator off s.
func splitOp(s string) (Op, string) {
	for _, op := range []Op{OpGTE, OpLTE, OpGT, OpLT, OpEQ} {
		if strings.HasPrefix(s, string(op)) {
			return op, s[len(op):]
		}
	}
	return "", s
}

var relUnits = map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}

func parseTime(f *Filter, it item) error {
	f.raw = it.s
	expected := []string{"-24h", "+7d", ">2026-11-01", "<=2026-11-01T12:00:00Z", "2026-11-01"}
	s := it.s
	if s[0] == '-' || s[0] == '+' {
		if len(s) < 3 {
			return errAt(it.pos, fmt.Sprintf("%s: %q is not a time", f.Key, s), expected...)
		}
		unit, ok := relUnits[s[len(s)-1]]
		n, err := strconv.ParseInt(s[1:len(s)-1], 10, 64)
		if !ok || err != nil || n <= 0 || time.Duration(n) > maxRelative/unit {
			return errAt(it.pos, fmt.Sprintf("%s: %q is not a relative time", f.Key, s),
				"a sign, a positive number and a unit m, h, d or w, like -24h")
		}
		f.Ago = time.Duration(n) * unit
		if s[0] == '-' {
			f.Op = OpGTE // seen within the last …
		} else {
			f.Op = OpLT // seen more than … ago
		}
		return nil
	}
	op, rest := splitOp(s)
	if op == OpEQ {
		return errAt(it.pos, fmt.Sprintf("%s: '=' is not supported for times", f.Key), "a bare date", ">", ">=", "<", "<=")
	}
	if rest == "" {
		return errAt(it.pos+len([]rune(op)), fmt.Sprintf("%s: missing date after %q", f.Key, op), "a date like 2026-11-01")
	}
	if d, err := time.Parse("2006-01-02", rest); err == nil {
		f.At = d.UTC()
		if op == "" {
			op = OpOn
		}
		f.Op = op
		return nil
	}
	var t time.Time
	var err error
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if t, err = time.Parse(layout, rest); err == nil {
			break
		}
	}
	if err != nil {
		return errAt(it.pos+len([]rune(op)), fmt.Sprintf("%s: %q is not a date or time", f.Key, rest), expected...)
	}
	if op == "" {
		return errAt(it.pos, fmt.Sprintf("%s: a time needs an operator", f.Key), ">", ">=", "<", "<=")
	}
	f.Op, f.At = op, t.UTC()
	return nil
}

func parseNumber(f *Filter, it item) error {
	f.raw = it.s
	op, rest := splitOp(it.s)
	if op == "" {
		op = OpEQ
	}
	mult := int64(1)
	if n := len(rest); n > 0 {
		switch rest[n-1] {
		case 'k', 'K':
			mult, rest = 1000, rest[:n-1]
		case 'm', 'M':
			mult, rest = 1_000_000, rest[:n-1]
		}
	}
	n, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || n < 0 || n > maxNumberValue/mult {
		return errAt(it.pos, fmt.Sprintf("%s: %q is not a count", f.Key, it.s),
			"an optional >, >=, <, <=, = and a whole number, like >100 or >=1k")
	}
	f.Op, f.Number = op, n*mult
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func appendUnique(list []string, v string) []string {
	if contains(list, v) {
		return list
	}
	return append(list, v)
}
