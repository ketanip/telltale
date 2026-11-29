package errortracker

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// Grouping (task 4.1). An event's grouping hash decides its issue. The rules, in order:
//
//  1. SDK fingerprint (`fingerprint: [...]`): each entry is a literal component, except variables:
//     `{{ default }}` expands to the default components below; `{{ transaction }}`, `{{ type }}`,
//     `{{ message }}`, `{{ level }}`, `{{ logger }}` and `{{ function }}` to those event values.
//  2. Exception (not synthetic): for every exception in the chain, its type plus the stack frames
//     (module, else normalised filename; normalised function, else the context line when there is no
//     function). Only in-app frames are used; when no frame of the event is in-app, all frames. Line
//     and column numbers are never used, so a deploy that moves code does not split issues. An
//     exception without frames contributes its type and parameterised value.
//  3. Message: JS `captureMessage` sends a synthetic exception (`mechanism.synthetic`, no type): it is
//     grouped by its message, not by the stack (ingest spec Q21). Message events group by the
//     logentry template (`logentry.message` when params were sent, else the formatted message),
//     parameterised (numbers, UUIDs, hex ids, IPs, timestamps → placeholders).
//  4. Stack only: no exception and no message, but a thread stack (`threads`, crashed → current →
//     first): its frames as in 2.
//  5. Fallback: one group per project for events with nothing to group by (the transaction, when set).
//
// The hash is the first 16 bytes of SHA-256 over a version tag and the length-prefixed components.
// GroupingVersion goes into the hash, so a later change of rules creates new hashes deliberately
// instead of silently mixing old and new groups.

// Grouping versions, mixed into every hash.
//
// Version 2 (Phase 12) is version 1 run on symbolicated frames: JavaScript events whose frames the
// Symbolicator mapped through a source map group by the original files and functions. Events it left
// unchanged (every non-JS event, and JS events without an uploaded map) give exactly the components they
// gave under version 1, so they keep hashing under the version 1 tag: their existing issues continue
// unchanged across the upgrade. A JS error that starts being symbolicated (maps uploaded for its release)
// gets a new, version 2 hash and therefore a new issue, once, as in Sentry when source maps start
// resolving; the minified-frame issue stops receiving events from that release on.
const (
	GroupingVersion   = "tt-grouping-2" // symbolicated events
	GroupingVersionV1 = "tt-grouping-1" // events grouped as sent
)

// Hash is a grouping hash (issue_fingerprints.hash).
type Hash [16]byte

// Grouping is the result of grouping one event: its hash and the issue fields derived from it.
type Grouping struct {
	Hash       Hash
	Version    string // the grouping version mixed into Hash
	Type       string // error | default
	Title      string // ≤ 512 runes
	Culprit    string // ≤ 512 runes
	Metadata   string // JSON object
	Components []string
}

// Group computes the grouping of one event. payload is the normalised event JSON from ingest (may be
// nil; then only the record is used).
func Group(rec *ingest.EventRecord, payload []byte) Grouping {
	return groupVersion(rec, payload, GroupingVersionV1)
}

func groupVersion(rec *ingest.EventRecord, payload []byte, version string) Grouping {
	var p gPayload
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &p); err != nil {
			p = gPayload{}
		}
	}
	g := grouper{rec: rec, p: &p, version: version}
	return g.group()
}

type grouper struct {
	rec     *ingest.EventRecord
	p       *gPayload
	version string
}

func (g *grouper) synthetic() bool {
	e := g.rec.Exception
	return e != nil && e.MechanismSynthetic != nil && *e.MechanismSynthetic
}

// exceptions returns the exception values to group by (all of the chain, oldest first).
func (g *grouper) exceptions() []gException {
	if g.synthetic() {
		return nil
	}
	vals := g.p.Exception.Values
	if len(vals) == 0 && g.rec.Exception != nil {
		// No payload: the record's last exception and top frame.
		e := gException{Type: lstr(g.rec.Exception.Type), Value: lstr(g.rec.Exception.Value), Module: lstr(g.rec.Exception.Module)}
		if f := g.rec.Frame; f != nil {
			e.Stacktrace = &gStack{Frames: []gFrame{{Filename: lstr(f.Filename), AbsPath: lstr(f.AbsPath),
				Module: lstr(f.Module), Function: lstr(f.Function), ContextLine: lstr(f.ContextLine), InApp: f.InApp}}}
		}
		vals = []gException{e}
	}
	out := vals[:0:0]
	for _, v := range vals {
		if v.Mechanism.Synthetic != nil && *v.Mechanism.Synthetic {
			continue
		}
		out = append(out, v)
	}
	return out
}

func (g *grouper) message() string {
	if t := strings.TrimSpace(string(g.p.Logentry.Message)); t != "" {
		return t
	}
	if m := strings.TrimSpace(g.rec.Message); m != "" {
		return m
	}
	if g.synthetic() && g.rec.Exception != nil {
		return strings.TrimSpace(g.rec.Exception.Value)
	}
	return ""
}

// defaultComponents are rules 2–5. kind is "exception", "message", "stack" or "fallback".
func (g *grouper) defaultComponents() (kind string, comps []string) {
	if excs := g.exceptions(); len(excs) > 0 {
		stacks := make([][]gFrame, len(excs))
		for i, e := range excs {
			if e.Stacktrace != nil {
				stacks[i] = e.Stacktrace.Frames
			}
		}
		// An exception without its own stack (native-style events) uses the crashed thread's.
		if last := len(excs) - 1; len(stacks[last]) == 0 {
			stacks[last] = g.threadFrames()
		}
		inApp := anyInApp(stacks...)
		for i, e := range excs {
			typ := strings.TrimSpace(string(e.Type))
			frames := frameComponents(stacks[i], inApp)
			if typ != "" {
				comps = append(comps, "type:"+typ)
			}
			if len(frames) == 0 || typ == "" {
				if v := firstLine(string(e.Value)); v != "" {
					comps = append(comps, "value:"+Parameterize(v))
				}
			}
			comps = append(comps, frames...)
		}
		if len(comps) > 0 {
			return "exception", comps
		}
	}
	if m := g.message(); m != "" {
		return "message", []string{"message:" + Parameterize(m)}
	}
	if frames := g.threadFrames(); len(frames) > 0 {
		if comps := frameComponents(frames, anyInApp(frames)); len(comps) > 0 {
			return "stack", comps
		}
	}
	return "fallback", []string{"transaction:" + g.rec.Transaction}
}

func (g *grouper) threadFrames() []gFrame {
	ts := g.p.Threads.Values
	pick := func(ok func(gThread) bool) []gFrame {
		for _, t := range ts {
			if ok(t) && t.Stacktrace != nil && len(t.Stacktrace.Frames) > 0 {
				return t.Stacktrace.Frames
			}
		}
		return nil
	}
	if f := pick(func(t gThread) bool { return t.Crashed != nil && *t.Crashed }); f != nil {
		return f
	}
	if f := pick(func(t gThread) bool { return t.Current != nil && *t.Current }); f != nil {
		return f
	}
	return pick(func(gThread) bool { return true })
}

func (g *grouper) group() Grouping {
	kind, comps := g.defaultComponents()
	if fp := g.rec.Fingerprint; len(fp) > 0 {
		var out []string
		for _, entry := range fp {
			switch v := fingerprintVar(entry); v {
			case "":
				out = append(out, "fp:"+entry)
			case "default":
				out = append(out, comps...)
			case "transaction":
				out = append(out, "transaction:"+g.rec.Transaction)
			case "type":
				t := ""
				if g.rec.Exception != nil && !g.synthetic() {
					t = g.rec.Exception.Type
				}
				out = append(out, "type:"+t)
			case "message":
				out = append(out, "message:"+Parameterize(g.message()))
			case "level":
				out = append(out, "level:"+g.rec.Level)
			case "logger":
				out = append(out, "logger:"+g.rec.Logger)
			case "function":
				fn := ""
				if g.rec.Frame != nil {
					fn = normFunction(g.rec.Frame.Function)
				}
				out = append(out, "function:"+fn)
			default:
				out = append(out, "fp:"+entry) // unknown variable: literal
			}
		}
		kind, comps = "fingerprint", out
	}
	res := Grouping{Hash: hashComponents(g.version, kind, comps), Version: g.version, Components: comps}
	g.describe(&res)
	return res
}

// describe fills type, title, culprit and metadata like Sentry: "TypeError: Cannot read …" for
// exceptions, the first line of the message otherwise; culprit = transaction, else the top in-app
// frame ("module in function").
func (g *grouper) describe(res *Grouping) {
	md := issueMetadata{}
	if e := g.rec.Exception; e != nil && !g.synthetic() && (e.Type != "" || e.Value != "") {
		res.Type = "error"
		md.Type = e.Type
		md.Value = truncateRunes(firstLine(e.Value), 512)
		switch {
		case e.Type != "" && md.Value != "":
			res.Title = e.Type + ": " + md.Value
		case e.Type != "":
			res.Title = e.Type
		default:
			res.Title = md.Value
		}
	} else {
		res.Type = "default"
		m := firstLine(g.rec.Message)
		if m == "" {
			m = firstLine(g.message())
		}
		if m == "" {
			m = "<unlabeled event>"
		}
		res.Title = m
		md.Title = truncateRunes(m, 512)
	}
	if f := g.rec.Frame; f != nil {
		md.Filename = normFilename(f.Filename)
		if md.Filename == "" {
			md.Filename = normFilename(f.AbsPath)
		}
		md.Function = normFunction(f.Function)
		md.Module = f.Module
	}
	res.Culprit = g.rec.Transaction
	if res.Culprit == "" {
		res.Culprit = frameCulprit(md.Module, md.Filename, md.Function)
	}
	res.Title = truncateRunes(res.Title, 512)
	res.Culprit = truncateRunes(res.Culprit, 512)
	b, _ := json.Marshal(md)
	res.Metadata = string(b)
}

type issueMetadata struct {
	Type     string `json:"type,omitempty"`
	Value    string `json:"value,omitempty"`
	Title    string `json:"title,omitempty"`
	Filename string `json:"filename,omitempty"`
	Module   string `json:"module,omitempty"`
	Function string `json:"function,omitempty"`
}

func frameCulprit(module, filename, function string) string {
	where := module
	if where == "" {
		where = filename
	}
	switch {
	case where != "" && function != "":
		return where + " in " + function
	case where != "":
		return where
	default:
		return function
	}
}

func hashComponents(version, kind string, comps []string) Hash {
	h := sha256.New()
	var n [4]byte
	write := func(s string) {
		binary.BigEndian.PutUint32(n[:], uint32(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write(version)
	write(kind)
	for _, c := range comps {
		write(c)
	}
	var out Hash
	copy(out[:], h.Sum(nil))
	return out
}

// fingerprintVar returns the variable name of "{{ name }}" (lower case), or "" for a literal.
func fingerprintVar(s string) string {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "{{") || !strings.HasSuffix(t, "}}") {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(t[2 : len(t)-2]))
}

// ---------------------------------------------------------------------------------------------------------
// Frames
// ---------------------------------------------------------------------------------------------------------

// frameInApp is the frame's in_app flag, or, when the SDK did not say (sentry-python), a heuristic:
// library and runtime paths are not in-app (ingest spec Q23 leaves this to the grouper).
func frameInApp(f *gFrame) bool {
	if f.InApp != nil {
		return *f.InApp
	}
	for _, p := range []string{string(f.AbsPath), string(f.Filename)} {
		if p == "" {
			continue
		}
		lp := strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
		for _, marker := range notInAppMarkers {
			if strings.Contains(lp, marker) {
				return false
			}
		}
		for _, prefix := range notInAppPrefixes {
			if strings.HasPrefix(lp, prefix) {
				return false
			}
		}
	}
	return true
}

var notInAppMarkers = []string{"/site-packages/", "/dist-packages/", "/node_modules/", "/lib/python", "/usr/lib/",
	"/usr/local/lib/", "/go/pkg/mod/", "/vendor/"}

var notInAppPrefixes = []string{"node:", "<frozen", "internal/", "<string>"}

func anyInApp(stacks ...[]gFrame) bool {
	for _, s := range stacks {
		for i := range s {
			if frameInApp(&s[i]) {
				return true
			}
		}
	}
	return false
}

// frameComponents lists the grouping components of a stack: in-app frames only when onlyInApp.
func frameComponents(frames []gFrame, onlyInApp bool) []string {
	var out []string
	for i := range frames {
		f := &frames[i]
		if onlyInApp && !frameInApp(f) {
			continue
		}
		where := strings.TrimSpace(string(f.Module))
		if where != "" {
			where = "m:" + where
		} else if fn := normFilename(string(f.Filename)); fn != "" {
			where = "f:" + fn
		} else if fn := normFilename(string(f.AbsPath)); fn != "" {
			where = "f:" + fn
		}
		what := normFunction(string(f.Function))
		if what != "" {
			what = "fn:" + what
		} else if cl := strings.TrimSpace(string(f.ContextLine)); cl != "" && len(cl) <= 200 {
			what = "ctx:" + cl
		}
		if where == "" && what == "" {
			continue
		}
		out = append(out, "frame:"+where+"|"+what)
	}
	return out
}

var (
	reHashToken = regexp.MustCompile(`[0-9a-fA-F]{8,}`)
	reAddress   = regexp.MustCompile(`0x[0-9a-fA-F]+`)
)

// normFilename strips what changes between deploys or hosts: URL scheme, host and port, query and
// fragment; Windows separators become "/"; long hex tokens (bundle hashes) become "<hash>".
func normFilename(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		rest := s[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			s = rest[j:]
		} else {
			s = "/"
		}
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, `\`, "/")
	return reHashToken.ReplaceAllString(s, "<hash>")
}

// normFunction drops anonymous markers and memory addresses.
func normFunction(s string) string {
	s = strings.TrimSpace(s)
	switch s {
	case "?", "<anonymous>", "anonymous", "<unknown>":
		return ""
	}
	return reAddress.ReplaceAllString(s, "0x?")
}

// ---------------------------------------------------------------------------------------------------------
// Messages
// ---------------------------------------------------------------------------------------------------------

var (
	reUUID   = regexp.MustCompile(`\b[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}\b`)
	reDate   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?`)
	reIPv4   = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	reHexLit = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)
	reHexID  = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)
	reNumber = regexp.MustCompile(`\b\d+(?:\.\d+)?`)
)

// Parameterize replaces variable parts of a message (UUIDs, timestamps, IPs, hex ids, numbers) with
// placeholders, so "order 1234 failed" and "order 5678 failed" group together. A hex id is a token of
// 8+ hex characters with both a digit and a letter (so words such as "deadbeef" or "accepted" stay).
func Parameterize(s string) string {
	s = reUUID.ReplaceAllString(s, "<uuid>")
	s = reDate.ReplaceAllString(s, "<date>")
	s = reIPv4.ReplaceAllString(s, "<ip>")
	s = reHexLit.ReplaceAllString(s, "<hex>")
	s = reHexID.ReplaceAllStringFunc(s, func(tok string) string {
		if strings.ContainsAny(tok, "0123456789") && strings.ContainsAny(tok, "abcdefABCDEF") {
			return "<hex>"
		}
		return tok
	})
	return reNumber.ReplaceAllString(s, "<int>")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// ---------------------------------------------------------------------------------------------------------
// Payload view (only what grouping reads; everything else is skipped by the decoder)
// ---------------------------------------------------------------------------------------------------------

type gPayload struct {
	Exception struct {
		Values []gException `json:"values"`
	} `json:"exception"`
	Threads struct {
		Values []gThread `json:"values"`
	} `json:"threads"`
	Logentry struct {
		Message lstr `json:"message"`
	} `json:"logentry"`
}

type gException struct {
	Type      lstr `json:"type"`
	Value     lstr `json:"value"`
	Module    lstr `json:"module"`
	Mechanism struct {
		Synthetic *bool `json:"synthetic"`
	} `json:"mechanism"`
	Stacktrace *gStack `json:"stacktrace"`
}

type gThread struct {
	Crashed    *bool   `json:"crashed"`
	Current    *bool   `json:"current"`
	Stacktrace *gStack `json:"stacktrace"`
}

type gStack struct {
	Frames []gFrame `json:"frames"`
}

type gFrame struct {
	Filename    lstr  `json:"filename"`
	AbsPath     lstr  `json:"abs_path"`
	Module      lstr  `json:"module"`
	Function    lstr  `json:"function"`
	ContextLine lstr  `json:"context_line"`
	InApp       *bool `json:"in_app"`
}

// lstr is a lenient string: JSON strings as is, numbers and booleans as text, null and anything else
// as "". A wrong type in one field must not stop grouping of the whole event.
type lstr string

func (s *lstr) UnmarshalJSON(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	switch b[0] {
	case '"':
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = lstr(v)
	case 'n', '{', '[':
		*s = ""
	default:
		*s = lstr(b)
	}
	return nil
}
