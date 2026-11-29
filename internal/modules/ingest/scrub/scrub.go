// Package scrub implements ingest.Scrubber: PII/PHI scrubbing of item payloads in ingest, after IP inference
// and before anything is queued, logged or stored (D26, D27, D28, ingest spec section 9.2, step 12 of 10).
//
// It walks the normalised payload map in place:
//
//   - keys that match a sensitive name (rule sets passwords, auth_headers, cookies, plus privacy.scrubbing.fields)
//     keep the key and get the replacement as value;
//   - string values have matches of card numbers (Luhn-checked), national ids, e-mail addresses, "Bearer …" /
//     "Basic …" credentials and privacy.scrubbing.patterns replaced;
//   - IP addresses (user.ip_address, session attrs.ip_address, request.env.REMOTE_ADDR, client-IP request
//     headers) are kept, anonymised (/24, /48) or dropped per privacy.scrubbing.ip;
//   - the compliance mode's extra removals (config.ComplianceFloor.Removals) are deleted.
//
// Code identity is never touched (ids, timestamps, level, platform, release, dist, environment, sdk, fingerprint,
// exception type/module, frame filename/abs_path/module/function/lineno/colno/context_line), so grouping and
// source maps are unaffected. Frame `vars` are always kept and scrubbed like any other field, in every mode (D28).
//
// Everything is compiled once in New; Scrub allocates only when it changes a value.
package scrub

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
)

// maxDepth bounds recursion; ingest already rejects payloads nested deeper than 64.
const maxDepth = 64

// Key-name needles of the built-in rule sets (spec 9.2), lowercase.
var (
	passwordSubstrings = []string{
		"password", "passwd", "pwd", "secret", "passphrase", "api_key", "apikey", "private_key", "privatekey",
		"credentials", "token", "mysql_pwd",
	}
	authHeaderNames = []string{
		"authorization", "proxy-authorization", "x-api-key", "x-sentry-auth", "x-auth-token", "x-csrf-token",
	}
	cookieNames      = []string{"cookie", "set-cookie"}
	cookieSubstrings = []string{"session", "sessionid", "csrftoken"}
	// ipHeaderNames are the request headers that carry a client IP (spec 9.2, IP handling).
	ipHeaderNames = []string{"x-forwarded-for", "x-real-ip", "cf-connecting-ip", "true-client-ip"}
)

var (
	ssnRE   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	emailRE = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9\-]+(?:\.[A-Za-z0-9\-]+)*\.[A-Za-z]{2,}`)
)

// Scrubber is the compiled scrubber. It is safe for concurrent use and implements ingest.Scrubber.
type Scrubber struct {
	src  config.Scrubbing // the (merged) rules it was built from, for Extend
	mode string

	rules    bool   // rule-based scrubbing on (privacy.scrubbing.enabled)
	repl     string // replacement text
	replV    any    // repl boxed once, so assigning it allocates nothing
	keySubs  []string
	keyExact []string
	bearer   bool // auth_headers: "Bearer …" / "Basic …" values
	cookies  bool // cookies: request.cookies values
	cards    bool
	ssn      bool
	emails   bool
	patterns []*regexp.Regexp
	ip       int // config.IPStrictness

	rmRequestData, rmRequestCookies, rmQueryValues bool
	rmUsername, rmName, rmGeo, rmEmail             bool
	rmExtra, rmCrumbData                           bool
}

var _ ingest.Scrubber = (*Scrubber)(nil)

// New compiles the scrubber for a privacy config (as loaded by config.Load) and a compliance mode. The mode
// adds its extra removals; the floors themselves are checked at config load (config.validateCompliance).
func New(p config.Privacy, mode string) (*Scrubber, error) {
	if mode == "" {
		mode = config.ModeNone
	}
	floor, ok := config.ComplianceFloors(mode)
	if !ok {
		return nil, fmt.Errorf("scrub: unknown compliance mode %q", mode)
	}
	sc := p.Scrubbing
	if sc.Replacement == "" {
		sc.Replacement = config.DefaultReplacement
	}
	if sc.IP == "" {
		sc.IP = config.IPKeep
	}
	s := &Scrubber{
		src:   sc,
		mode:  mode,
		rules: sc.On(),
		repl:  sc.Replacement,
		replV: sc.Replacement,
		ip:    config.IPStrictness(sc.IP),
	}
	if s.ip < 0 {
		return nil, fmt.Errorf("scrub: privacy.scrubbing.ip %q must be one of: keep, anonymize, drop", sc.IP)
	}
	for _, rs := range sc.RuleSets {
		switch rs {
		case config.RuleSetPasswords:
			s.keySubs = append(s.keySubs, passwordSubstrings...)
		case config.RuleSetAuthHeaders:
			s.keyExact = append(s.keyExact, authHeaderNames...)
			s.bearer = true
		case config.RuleSetCookies:
			s.keyExact = append(s.keyExact, cookieNames...)
			s.keySubs = append(s.keySubs, cookieSubstrings...)
			s.cookies = true
		case config.RuleSetCardNumbers:
			s.cards = true
		case config.RuleSetNationalIDs:
			s.ssn = true
		case config.RuleSetEmails:
			s.emails = true
		default:
			return nil, fmt.Errorf("scrub: unknown rule set %q", rs)
		}
	}
	for _, f := range sc.Fields {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" {
			s.keySubs = append(s.keySubs, f)
		}
	}
	s.keySubs = dedupe(s.keySubs)
	s.keyExact = dedupe(s.keyExact)
	for i, pat := range sc.Patterns {
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("scrub: privacy.scrubbing.patterns[%d]: %w", i, err)
		}
		s.patterns = append(s.patterns, re)
	}
	s.rmRequestData = floor.HasRemoval(config.RemoveRequestData)
	s.rmRequestCookies = floor.HasRemoval(config.RemoveRequestCookies)
	s.rmQueryValues = floor.HasRemoval(config.RemoveRequestQueryValues)
	s.rmUsername = floor.HasRemoval(config.RemoveUserUsername)
	s.rmName = floor.HasRemoval(config.RemoveUserName)
	s.rmGeo = floor.HasRemoval(config.RemoveUserGeo)
	s.rmEmail = floor.HasRemoval(config.RemoveUserEmail)
	s.rmExtra = floor.HasRemoval(config.RemoveExtra)
	s.rmCrumbData = floor.HasRemoval(config.RemoveBreadcrumbData)
	return s, nil
}

// dedupe sorts and removes repeated needles (rule sets and fields may overlap).
func dedupe(in []string) []string {
	slices.Sort(in)
	in = slices.Compact(in)
	return in
}

// Scrub implements ingest.Scrubber.
func (s *Scrubber) Scrub(_ context.Context, in ingest.ScrubInput) {
	s.Payload(in.Type, in.Payload)
}

// Payload scrubs one item payload of the given type in place.
func (s *Scrubber) Payload(typ ingest.ItemType, m map[string]any) {
	if m == nil {
		return
	}
	switch typ {
	case ingest.ItemEvent:
		s.event(m)
	case ingest.ItemSession:
		s.session(m)
	case ingest.ItemSessions:
		s.sessions(m)
	case ingest.ItemCheckIn:
		if s.rules {
			s.contexts(getMap(m, "contexts"))
		}
	}
}

// ---------------------------------------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------------------------------------

func (s *Scrubber) event(m map[string]any) {
	if s.rmExtra {
		delete(m, "extra")
	}
	s.request(m)
	s.user(getMap(m, "user"))
	crumbs := getList(getMap(m, "breadcrumbs"), "values")
	if s.rmCrumbData {
		for _, c := range crumbs {
			if b, ok := c.(map[string]any); ok {
				delete(b, "data")
			}
		}
	}
	if !s.rules {
		return
	}
	s.stringField(m, "message")
	if le := getMap(m, "logentry"); le != nil {
		s.stringField(le, "message")
		s.stringField(le, "formatted")
		s.field(le, "params")
	}
	for _, ex := range valuesOf(m["exception"]) {
		e, ok := ex.(map[string]any)
		if !ok {
			continue
		}
		s.stringField(e, "value")
		if mech := getMap(e, "mechanism"); mech != nil {
			s.field(mech, "data")
		}
		s.frames(getMap(e, "stacktrace"))
	}
	for _, th := range valuesOf(m["threads"]) {
		if t, ok := th.(map[string]any); ok {
			s.frames(getMap(t, "stacktrace"))
		}
	}
	if tags := getMap(m, "tags"); tags != nil {
		s.walkMap(tags, 1)
	}
	s.contexts(getMap(m, "contexts"))
	s.field(m, "extra")
	for _, c := range crumbs {
		b, ok := c.(map[string]any)
		if !ok {
			continue
		}
		s.stringField(b, "message")
		s.field(b, "data")
	}
	// Everything else ("anything else is stored as-is", spec 7.1: transaction, server_name, culprit, custom
	// top-level keys) is scrubbed generically, except code identity and the sections handled above.
	for k, v := range m {
		if _, skip := eventRootHandled[k]; !skip {
			s.entry(m, k, v, 1)
		}
	}
}

// eventRootHandled are the event keys the generic pass skips: code identity that is never touched (spec 9.2)
// and the sections scrubbed explicitly above.
var eventRootHandled = map[string]struct{}{
	// never touched
	"event_id": {}, "timestamp": {}, "start_timestamp": {}, "received": {}, "level": {}, "platform": {},
	"release": {}, "dist": {}, "environment": {}, "sdk": {}, "fingerprint": {}, "debug_meta": {}, "type": {},
	"modules": {}, "_meta": {},
	// handled explicitly
	"message": {}, "logentry": {}, "exception": {}, "threads": {}, "tags": {}, "contexts": {}, "extra": {},
	"breadcrumbs": {}, "request": {}, "user": {},
}

// frames scrubs frame `vars` (kept in every mode, D28). Nothing else of a frame is touched.
func (s *Scrubber) frames(st map[string]any) {
	for _, f := range getList(st, "frames") {
		if fr, ok := f.(map[string]any); ok {
			s.field(fr, "vars")
		}
	}
}

// contexts scrubs every context; trace ids are ids and stay as sent.
func (s *Scrubber) contexts(ctxs map[string]any) {
	for name, v := range ctxs {
		c, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if name != "trace" {
			s.walkMap(c, 1)
			continue
		}
		for k, fv := range c {
			switch k {
			case "trace_id", "span_id", "parent_span_id", "op", "status", "type":
				continue
			}
			s.entry(c, k, fv, 1)
		}
	}
}

func (s *Scrubber) user(u map[string]any) {
	if u == nil {
		return
	}
	if s.rmUsername {
		delete(u, "username")
	}
	if s.rmName {
		delete(u, "name")
	}
	if s.rmGeo {
		delete(u, "geo")
	}
	if s.rmEmail {
		delete(u, "email")
	}
	s.ipField(u, "ip_address")
	if !s.rules {
		return
	}
	for k, v := range u {
		switch k {
		case "id", "ip_address":
			continue
		case "email":
			if s.emails && v != nil {
				u[k] = s.replV
				continue
			}
		}
		s.entry(u, k, v, 1)
	}
}

func (s *Scrubber) request(m map[string]any) {
	r := getMap(m, "request")
	if r == nil {
		return
	}
	if s.rmRequestData {
		delete(r, "data")
	}
	if s.rmRequestCookies {
		delete(r, "cookies")
	}
	s.headers(r)
	if env := getMap(r, "env"); env != nil {
		s.ipField(env, "REMOTE_ADDR")
		if s.rules {
			for k, v := range env {
				if k != "REMOTE_ADDR" {
					s.entry(env, k, v, 1)
				}
			}
		}
	}
	if v, ok := r["query_string"]; ok && v != nil && (s.rules || s.rmQueryValues) {
		if nv, changed := s.query(v); changed {
			r["query_string"] = nv
		}
	}
	if u, ok := r["url"].(string); ok && (s.rules || s.rmQueryValues) {
		if nu, changed := s.url(u); changed {
			r["url"] = nu
		}
	}
	if !s.rules {
		return
	}
	if c, ok := r["cookies"]; ok && c != nil {
		if s.cookies {
			r["cookies"] = s.filterAllValues(c)
		} else {
			s.field(r, "cookies")
		}
	}
	s.field(r, "data")
	s.stringField(r, "fragment")
}

// headers scrubs request.headers (an object or a list of [name, value] pairs).
func (s *Scrubber) headers(r map[string]any) {
	switch h := r["headers"].(type) {
	case map[string]any:
		for k, v := range h {
			if isIPHeader(k) {
				s.ipField(h, k)
				continue
			}
			if s.rules {
				s.entry(h, k, v, 1)
			}
		}
	case []any:
		out := h[:0:0]
		dropped := false
		for _, p := range h {
			pair, ok := p.([]any)
			if !ok || len(pair) != 2 {
				out = append(out, p)
				continue
			}
			name, _ := pair[0].(string)
			if isIPHeader(name) {
				if val, ok := pair[1].(string); ok {
					nv, keep := s.ipValue(val)
					if !keep {
						dropped = true
						continue
					}
					pair[1] = nv
				}
				out = append(out, p)
				continue
			}
			if s.rules && pair[1] != nil {
				if s.keyMatch(name) {
					pair[1] = s.replV
				} else if nv, changed := s.value(pair[1], 1); changed {
					pair[1] = nv
				}
			}
			out = append(out, p)
		}
		if dropped {
			r["headers"] = out
		}
	}
}

// filterAllValues replaces every value of a cookies object (names kept) or a whole cookie string.
func (s *Scrubber) filterAllValues(v any) any {
	switch c := v.(type) {
	case map[string]any:
		for k, cv := range c {
			if cv != nil {
				c[k] = s.replV
			}
		}
		return c
	case []any:
		for _, p := range c {
			if pair, ok := p.([]any); ok && len(pair) == 2 && pair[1] != nil {
				pair[1] = s.replV
			}
		}
		return c
	}
	return s.replV
}

// ---------------------------------------------------------------------------------------------------------
// Sessions
// ---------------------------------------------------------------------------------------------------------

func (s *Scrubber) session(m map[string]any) {
	s.ipField(getMap(m, "attrs"), "ip_address")
	if s.rules {
		s.stringField(m, "did")
	}
}

func (s *Scrubber) sessions(m map[string]any) {
	s.ipField(getMap(m, "attrs"), "ip_address")
	if !s.rules {
		return
	}
	for _, a := range getList(m, "aggregates") {
		if b, ok := a.(map[string]any); ok {
			s.stringField(b, "did")
		}
	}
}

// ---------------------------------------------------------------------------------------------------------
// Generic walk
// ---------------------------------------------------------------------------------------------------------

// walkMap scrubs every entry of an object.
func (s *Scrubber) walkMap(m map[string]any, depth int) {
	for k, v := range m {
		s.entry(m, k, v, depth)
	}
}

// entry scrubs m[k] = v: a sensitive key replaces the value, otherwise the value is scrubbed.
func (s *Scrubber) entry(m map[string]any, k string, v any, depth int) {
	if v == nil {
		return
	}
	if s.keyMatch(k) {
		m[k] = s.replV
		return
	}
	if nv, changed := s.value(v, depth); changed {
		m[k] = nv
	}
}

// field scrubs m[k] when present.
func (s *Scrubber) field(m map[string]any, k string) {
	if v, ok := m[k]; ok && v != nil {
		if nv, changed := s.value(v, 1); changed {
			m[k] = nv
		}
	}
}

// stringField scrubs m[k] when it is a string.
func (s *Scrubber) stringField(m map[string]any, k string) {
	if str, ok := m[k].(string); ok {
		if ns, changed := s.str(str); changed {
			m[k] = ns
		}
	}
}

// value scrubs any JSON value; changed reports whether the caller must store the returned value. Objects and
// lists are scrubbed in place (changed false).
func (s *Scrubber) value(v any, depth int) (any, bool) {
	if depth > maxDepth {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		ns, changed := s.str(x)
		if changed {
			return ns, true
		}
	case json.Number:
		if s.cards && isCardNumber(string(x)) {
			return s.replV, true
		}
	case map[string]any:
		s.walkMap(x, depth+1)
	case []any:
		for i, e := range x {
			if e == nil {
				continue
			}
			if ne, changed := s.value(e, depth+1); changed {
				x[i] = ne
			}
		}
	}
	return nil, false
}

// str scrubs one string value with the value rules (credentials, cards, national ids, emails, patterns).
func (s *Scrubber) str(v string) (string, bool) {
	if len(v) == 0 {
		return v, false
	}
	if s.bearer && (hasPrefixFold(v, "bearer ") || hasPrefixFold(v, "basic ")) {
		return s.repl, true
	}
	out, changed := v, false
	if s.cards {
		if ns, ok := replaceCards(out, s.repl); ok {
			out, changed = ns, true
		}
	}
	if s.ssn && strings.IndexByte(out, '-') >= 0 && ssnRE.MatchString(out) {
		out, changed = ssnRE.ReplaceAllLiteralString(out, s.repl), true
	}
	if s.emails && strings.IndexByte(out, '@') >= 0 && emailRE.MatchString(out) {
		out, changed = emailRE.ReplaceAllLiteralString(out, s.repl), true
	}
	for _, re := range s.patterns {
		if re.MatchString(out) {
			out, changed = re.ReplaceAllLiteralString(out, s.repl), true
		}
	}
	return out, changed
}

// keyMatch reports whether an object key (or header name) is sensitive.
func (s *Scrubber) keyMatch(k string) bool {
	for _, n := range s.keySubs {
		if containsFold(k, n) {
			return true
		}
	}
	for _, n := range s.keyExact {
		if headerNameIs(k, n) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------------------------------------
// Query strings and URLs
// ---------------------------------------------------------------------------------------------------------

// query scrubs request.query_string in any of its forms: "a=1&b=2", {a: 1}, [[a, 1]].
func (s *Scrubber) query(v any) (any, bool) {
	switch q := v.(type) {
	case string:
		return s.queryString(q)
	case map[string]any:
		for k, qv := range q {
			if qv == nil {
				continue
			}
			if s.rmQueryValues {
				q[k] = s.replV
				continue
			}
			s.entry(q, k, qv, 1)
		}
	case []any:
		for _, p := range q {
			pair, ok := p.([]any)
			if !ok || len(pair) != 2 || pair[1] == nil {
				continue
			}
			name, _ := pair[0].(string)
			switch {
			case s.rmQueryValues || s.keyMatch(name):
				pair[1] = s.replV
			default:
				if nv, changed := s.value(pair[1], 1); changed {
					pair[1] = nv
				}
			}
		}
	}
	return nil, false
}

// queryString scrubs "a=1&b=2": sensitive parameter names get the replacement, values the value rules
// (matched on the percent-decoded value). Unchanged input is returned without allocating.
func (s *Scrubber) queryString(q string) (string, bool) {
	if q == "" {
		return q, false
	}
	var b strings.Builder
	changed := false
	start := 0
	for start <= len(q) {
		end := strings.IndexByte(q[start:], '&')
		if end < 0 {
			end = len(q)
		} else {
			end += start
		}
		part := q[start:end]
		name, val, hasVal := strings.Cut(part, "=")
		newVal, partChanged := val, false
		if hasVal && val != "" {
			switch {
			case s.rmQueryValues || (s.rules && s.keyMatch(unescape(name))):
				newVal, partChanged = s.repl, true
			case s.rules:
				if ns, ok := s.str(unescape(val)); ok {
					newVal, partChanged = ns, true
				}
			}
		}
		if partChanged && !changed {
			changed = true
			b.Grow(len(q))
			b.WriteString(q[:start])
		}
		if changed {
			if partChanged {
				b.WriteString(name)
				b.WriteByte('=')
				b.WriteString(newVal)
			} else {
				b.WriteString(part)
			}
			if end < len(q) {
				b.WriteByte('&')
			}
		}
		start = end + 1
	}
	if !changed {
		return q, false
	}
	return b.String(), true
}

// url scrubs the query part of request.url, then the whole string with the value rules.
func (s *Scrubber) url(u string) (string, bool) {
	out, changed := u, false
	if i := strings.IndexByte(u, '?'); i >= 0 {
		q, frag := u[i+1:], ""
		if j := strings.IndexByte(q, '#'); j >= 0 {
			q, frag = q[:j], q[j:]
		}
		if nq, ok := s.queryString(q); ok {
			out, changed = u[:i+1]+nq+frag, true
		}
	}
	if s.rules {
		if ns, ok := s.str(out); ok {
			out, changed = ns, true
		}
	}
	return out, changed
}

// ---------------------------------------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------------------------------------

func getMap(m map[string]any, k string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[k].(map[string]any)
	return v
}

func getList(m map[string]any, k string) []any {
	if m == nil {
		return nil
	}
	v, _ := m[k].([]any)
	return v
}

// valuesOf returns {"values": [...]} or a bare list.
func valuesOf(v any) []any {
	switch x := v.(type) {
	case map[string]any:
		return getList(x, "values")
	case []any:
		return x
	}
	return nil
}

func lower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// containsFold reports whether s contains needle (lowercase ASCII), ignoring ASCII case. No allocation.
func containsFold(s, needle string) bool {
	n := len(needle)
	if n == 0 || n > len(s) {
		return n == 0
	}
	first := needle[0]
	for i := 0; i+n <= len(s); i++ {
		if lower(s[i]) != first {
			continue
		}
		j := 1
		for j < n && lower(s[i+j]) == needle[j] {
			j++
		}
		if j == n {
			return true
		}
	}
	return false
}

func hasPrefixFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if lower(s[i]) != prefix[i] {
			return false
		}
	}
	return true
}

// headerNameIs compares a key with a lowercase header name ignoring case, treating '_' as '-' and allowing
// the CGI "HTTP_" prefix (request.env keys such as HTTP_AUTHORIZATION).
func headerNameIs(k, name string) bool {
	if len(k) == len(name)+5 && hasPrefixFold(k, "http") && (k[4] == '_' || k[4] == '-') {
		k = k[5:]
	}
	if len(k) != len(name) {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := lower(k[i])
		if c == '_' {
			c = '-'
		}
		if c != name[i] {
			return false
		}
	}
	return true
}

func isIPHeader(k string) bool {
	for _, n := range ipHeaderNames {
		if headerNameIs(k, n) {
			return true
		}
	}
	return false
}

// unescape percent-decodes a query component when it needs it; invalid escapes are kept as is.
func unescape(v string) string {
	if strings.IndexByte(v, '%') < 0 && strings.IndexByte(v, '+') < 0 {
		return v
	}
	var b []byte
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '+':
			c = ' '
		case c == '%' && i+2 < len(v) && isHex(v[i+1]) && isHex(v[i+2]):
			c = unhex(v[i+1])<<4 | unhex(v[i+2])
			i += 2
		}
		b = append(b, c)
	}
	return string(b)
}

func isHex(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case '0' <= c && c <= '9':
		return c - '0'
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}
