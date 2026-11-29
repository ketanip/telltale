package filters

import (
	"strings"
	"unicode/utf8"
)

type globKind uint8

const (
	globExact globKind = iota
	globContains
	globPrefix
	globSuffix
	globAny
	globGeneral
)

// glob is a compiled case-insensitive pattern: * matches any run, ? matches one character. The whole subject
// must match, so *text* is "contains". Literal-only shapes get allocation-free fast paths.
type glob struct {
	kind globKind
	lit  string // lowercased literal (fast kinds) or the lowercased full pattern (general)
}

func compileGlob(p string) (glob, bool) {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" || len(p) > MaxPatternLength {
		return glob{}, false
	}
	hasQ := strings.IndexByte(p, '?') >= 0
	stars := strings.Count(p, "*")
	switch {
	case stars == 0 && !hasQ:
		return glob{globExact, p}, true
	case hasQ:
		return glob{globGeneral, p}, true
	case strings.Trim(p, "*") == "":
		return glob{globAny, ""}, true
	}
	core := strings.Trim(p, "*")
	if strings.Contains(core, "*") {
		return glob{globGeneral, p}, true
	}
	lead, trail := strings.HasPrefix(p, "*"), strings.HasSuffix(p, "*")
	switch {
	case lead && trail:
		return glob{globContains, core}, true
	case trail:
		return glob{globPrefix, core}, true
	default:
		return glob{globSuffix, core}, true
	}
}

func (g glob) match(s string) bool {
	switch g.kind {
	case globAny:
		return true
	case globExact:
		return len(s) == len(g.lit) && foldIndex(s, g.lit) == 0
	case globContains:
		return foldIndex(s, g.lit) >= 0
	case globPrefix:
		return len(s) >= len(g.lit) && foldIndex(s[:len(g.lit)], g.lit) == 0
	case globSuffix:
		return len(s) >= len(g.lit) && foldIndex(s[len(s)-len(g.lit):], g.lit) == 0
	}
	return wildcardMatch(g.lit, strings.ToLower(s))
}

// foldIndex returns the index of the first occurrence of sub (already lowercase) in s, comparing ASCII
// letters case-insensitively, or -1. It does not allocate. A non-ASCII sub falls back to lowercasing s.
func foldIndex(s, sub string) int {
	if len(sub) == 0 {
		return 0
	}
	if !isASCII(sub) {
		return strings.Index(strings.ToLower(s), sub)
	}
	first := sub[0]
	for i := 0; i+len(sub) <= len(s); i++ {
		if lowerByte(s[i]) != first {
			continue
		}
		j := 1
		for ; j < len(sub); j++ {
			if lowerByte(s[i+j]) != sub[j] {
				break
			}
		}
		if j == len(sub) {
			return i
		}
	}
	return -1
}

func lowerByte(b byte) byte {
	if 'A' <= b && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// wildcardMatch matches p (lowercase) against s (lowercase) with * and ?, iteratively (no recursion,
// O(len(p)*len(s)) worst case).
func wildcardMatch(p, s string) bool {
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case pi < len(p) && p[pi] == '?':
			_, w := utf8.DecodeRuneInString(s[si:])
			si += w
			pi++
		case pi < len(p) && p[pi] == s[si]:
			pi++
			si++
		case star >= 0:
			mark++
			si = mark
			pi = star + 1
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
