package scrub

import (
	"net/netip"
	"strings"
)

// ---------------------------------------------------------------------------------------------------------
// IP handling (privacy.scrubbing.ip)
// ---------------------------------------------------------------------------------------------------------

// ipField applies IP handling to m[k] (a string): keep, anonymize in place, or delete.
func (s *Scrubber) ipField(m map[string]any, k string) {
	if m == nil || s.ip == 0 {
		return
	}
	v, ok := m[k]
	if !ok {
		return
	}
	str, isStr := v.(string)
	if !isStr {
		delete(m, k)
		return
	}
	if nv, keep := s.ipValue(str); keep {
		if nv != str {
			m[k] = nv
		}
	} else {
		delete(m, k)
	}
}

// ipValue applies IP handling to one value, which may be a comma-separated list (X-Forwarded-For).
// keep=false means the value must be removed. Under anonymize, entries that are not IP addresses are removed
// too (they cannot be checked, so they are not kept).
func (s *Scrubber) ipValue(v string) (string, bool) {
	switch s.ip {
	case 0:
		return v, true
	case 2:
		return "", false
	}
	if strings.IndexByte(v, ',') < 0 {
		a, ok := anonymizeIP(strings.TrimSpace(v))
		return a, ok
	}
	var parts []string
	for p := range strings.SplitSeq(v, ",") {
		if a, ok := anonymizeIP(strings.TrimSpace(p)); ok {
			parts = append(parts, a)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, ", "), true
}

// anonymizeIP zeroes the host part: IPv4 to /24, IPv6 to /48 (IPv4-mapped IPv6 is treated as IPv4).
func anonymizeIP(v string) (string, bool) {
	a, err := netip.ParseAddr(v)
	if err != nil {
		return "", false
	}
	a = a.WithZone("")
	bits := 48
	if a.Is4In6() {
		a = a.Unmap()
	}
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return "", false
	}
	out := p.Addr().String()
	if out == v {
		return v, true // already anonymised: keep the original string, no allocation for the caller
	}
	return out, true
}

// ---------------------------------------------------------------------------------------------------------
// Card numbers (rule set card_numbers)
// ---------------------------------------------------------------------------------------------------------

const (
	minCardDigits = 13
	maxCardDigits = 19
)

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isAlnum(c byte) bool { return isDigit(c) || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }

// luhn reports whether the digits pass the Luhn checksum.
func luhn(d []byte) bool {
	sum := 0
	double := false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}

// isCardNumber reports whether a whole JSON number is a card number (13–19 digits, Luhn).
func isCardNumber(n string) bool {
	if len(n) < minCardDigits || len(n) > maxCardDigits {
		return false
	}
	for i := 0; i < len(n); i++ {
		if !isDigit(n[i]) {
			return false
		}
	}
	var d [maxCardDigits]byte
	copy(d[:], n)
	return luhn(d[:len(n)])
}

// replaceCards replaces every card number in s: a run of 13–19 digits, optionally split by single spaces or
// dashes, standing alone (not glued to letters, other digits or a decimal point), that passes the Luhn check.
// It returns s and false without allocating when there is none.
func replaceCards(s, repl string) (string, bool) {
	total := 0
	for i := 0; i < len(s); i++ {
		if isDigit(s[i]) {
			total++
		}
	}
	if total < minCardDigits {
		return s, false
	}
	var b []byte
	last := 0
	var digits [maxCardDigits]byte
	for i := 0; i < len(s); {
		if !isDigit(s[i]) {
			i++
			continue
		}
		// Scan the run starting at i.
		n, end, j := 0, i, i
		for j < len(s) {
			c := s[j]
			if isDigit(c) {
				if n < maxCardDigits {
					digits[n] = c
				}
				n++
				j++
				end = j
				continue
			}
			if (c == ' ' || c == '-') && j+1 < len(s) && isDigit(s[j+1]) {
				j++
				continue
			}
			break
		}
		if n >= minCardDigits && n <= maxCardDigits && boundaryBefore(s, i) && boundaryAfter(s, end) &&
			luhn(digits[:n]) {
			if b == nil {
				b = make([]byte, 0, len(s))
			}
			b = append(b, s[last:i]...)
			b = append(b, repl...)
			last = end
		}
		i = end
	}
	if b == nil {
		return s, false
	}
	b = append(b, s[last:]...)
	return string(b), true
}

func boundaryBefore(s string, i int) bool {
	if i == 0 {
		return true
	}
	c := s[i-1]
	if isAlnum(c) {
		return false
	}
	if c == '.' && i >= 2 && isDigit(s[i-2]) {
		return false // fraction digits of a decimal number
	}
	return true
}

func boundaryAfter(s string, end int) bool {
	if end >= len(s) {
		return true
	}
	c := s[end]
	if isAlnum(c) {
		return false
	}
	if c == '.' && end+1 < len(s) && isDigit(s[end+1]) {
		return false // integer part of a decimal number
	}
	return true
}
