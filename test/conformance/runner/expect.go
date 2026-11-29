package runner

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Expect is one parsed expect.yml (EXPECT_FORMAT.md section 3).
type Expect struct {
	Path        string
	Version     int
	Scenario    string
	Description string
	Pending     string
	Setup       Setup
	Requests    []RequestExpect
}

// Setup is the per-fixture server setup (EXPECT_FORMAT.md 3.1).
type Setup struct {
	AllowedOrigins []string // nil means the default ["*"]
	Key            string   // active (default) | disabled | unknown
	IP             string   // keep (default) | anonymize | drop
}

// RequestExpect is one entry of `requests`.
type RequestExpect struct {
	File     string
	Line     int
	Response ResponseExpect
	HasItems bool
	Items    []ItemExpect
	// Records holds the record lists that were written, keyed by list name (events, check_ins, ...).
	Records map[string][]Record
}

// ResponseExpect is `response`.
type ResponseExpect struct {
	Status    int
	Body      string // id | empty | error | none
	ID        string
	HasID     bool
	Detail    any // string or matcher; checked only when HasDetail
	HasDetail bool
	Headers   []Field
}

// ItemExpect is one entry of `items`.
type ItemExpect struct {
	Type    string
	Outcome string
	Reason  string
	Line    int
}

// Record is one expected record: a subset of record fields.
type Record struct {
	Line   int
	Fields []Field
}

// Field is one expected name → value pair.
type Field struct {
	Name  string
	Value any
	Line  int
}

// RecordLists are the record list names in the order the runner checks them.
var RecordLists = []string{"events", "check_ins", "sessions", "session_aggregates", "client_reports"}

// listForItemType maps a handled item type to its record list.
var listForItemType = map[string]string{
	"event":         "events",
	"check_in":      "check_ins",
	"session":       "sessions",
	"sessions":      "session_aggregates",
	"client_report": "client_reports",
}

// ListForItemType returns the record list name of a handled item type ("" for other types).
func ListForItemType(t string) string { return listForItemType[t] }

// recordFields are the allowed record field names per list (EXPECT_FORMAT.md 3.5).
var recordFields = map[string][]string{
	"events": {"event_id", "timestamp", "received", "level", "platform", "logger", "transaction", "server_name",
		"release", "dist", "environment", "message", "handled", "exception.type", "exception.value",
		"exception.module", "exception.mechanism.type", "exception.mechanism.handled",
		"exception.mechanism.synthetic", "exceptions_count", "frame.filename", "frame.abs_path", "frame.module",
		"frame.function", "frame.lineno", "frame.colno", "frame.in_app", "frame.context_line", "frames_count",
		"user.id", "user.email", "user.username", "user.ip_address", "tags", "fingerprint", "contexts.os.name",
		"contexts.os.version", "contexts.browser.name", "contexts.browser.version", "contexts.runtime.name",
		"contexts.runtime.version", "contexts.device.family", "contexts.device.model", "contexts.trace.trace_id",
		"contexts.trace.span_id", "request.url", "request.method", "breadcrumbs_count", "sdk.name", "sdk.version",
		"debug_ids"},
	"check_ins": {"check_in_id", "monitor_slug", "status", "duration", "release", "environment",
		"monitor_config.schedule.type", "monitor_config.schedule.value", "monitor_config.schedule.unit",
		"monitor_config.checkin_margin", "monitor_config.max_runtime", "monitor_config.timezone",
		"monitor_config.failure_issue_threshold", "monitor_config.recovery_threshold", "trace_id"},
	"sessions": {"sid", "did", "seq", "init", "started", "timestamp", "duration", "status", "errors", "release",
		"environment", "ip_address"},
	"session_aggregates": {"started", "did", "exited", "errored", "abnormal", "crashed", "unhandled", "release",
		"environment"},
	"client_reports": {"timestamp", "discarded"},
}

// fieldKind says how a record field is compared.
type fieldKind int

const (
	kindScalar        fieldKind = iota
	kindTime                    // RFC 3339, 1 ms tolerance
	kindTags                    // map subset
	kindList                    // ordered list (fingerprint, debug_ids)
	kindUnorderedList           // list compared ignoring order (discarded)
)

func kindOf(name string) fieldKind {
	switch name {
	case "timestamp", "started", "received":
		return kindTime
	case "tags":
		return kindTags
	case "fingerprint", "debug_ids":
		return kindList
	case "discarded":
		return kindUnorderedList
	}
	return kindScalar
}

// listEntryKeys are the required keys of map entries in list fields.
var listEntryKeys = map[string][]string{
	"debug_ids": {"code_file", "debug_id"},
	"discarded": {"reason", "category", "quantity"},
}

var (
	outcomes    = []string{"kept", "dropped", "filtered", "rate_limited", "sampled", "invalid", "too_large"}
	bodyKinds   = []string{"id", "empty", "error", "none"}
	keyStates   = []string{"active", "disabled", "unknown"}
	ipModes     = []string{"keep", "anonymize", "drop"}
	reasonKinds = []string{"filtered", "rate_limited", "invalid"}
	matcherKeys = []string{"$any", "$absent", "$header_event_id", "$client_ip"}
)

// errList collects schema errors as "<file>:<line>: <message>".
type errList struct {
	path string
	errs []string
}

func (e *errList) add(n *yaml.Node, format string, a ...any) {
	line := 0
	if n != nil {
		line = n.Line
	}
	e.errs = append(e.errs, fmt.Sprintf("%s:%d: %s", e.path, line, fmt.Sprintf(format, a...)))
}

// ParseExpectFile reads and strictly parses one expect.yml. It returns every schema error it finds; the
// returned Expect is usable only when there are none.
func ParseExpectFile(path string) (*Expect, []string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s: %v", path, err)}
	}
	return ParseExpect(path, raw)
}

// ParseExpect parses expect.yml bytes; path is used in error messages.
func ParseExpect(path string, raw []byte) (*Expect, []string) {
	el := &errList{path: path}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, []string{fmt.Sprintf("%s: invalid YAML: %v", path, err)}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, []string{fmt.Sprintf("%s: expected one YAML document", path)}
	}
	ex := &Expect{Path: path}
	top := doc.Content[0]
	m := mapping(el, top, "top level")
	if m == nil {
		return nil, el.errs
	}
	allowed(el, m, "top level", "version", "scenario", "description", "pending", "setup", "requests")
	required(el, top, m, "top level", "version", "scenario", "description", "requests")

	if n := m["version"]; n != nil {
		if v, ok := intValue(el, n, "version"); ok {
			ex.Version = v
			if v != 1 {
				el.add(n, "version: must be 1, got %d", v)
			}
		}
	}
	ex.Scenario, _ = stringValue(el, m["scenario"], "scenario")
	ex.Description, _ = stringValue(el, m["description"], "description")
	if n := m["pending"]; n != nil {
		ex.Pending, _ = stringValue(el, n, "pending")
		if strings.TrimSpace(ex.Pending) == "" {
			el.add(n, "pending: must not be empty")
		}
	}
	if n := m["setup"]; n != nil {
		ex.Setup = parseSetup(el, n)
	}
	if ex.Setup.Key == "" {
		ex.Setup.Key = "active"
	}
	if ex.Setup.IP == "" {
		ex.Setup.IP = "keep"
	}
	if n := m["requests"]; n != nil {
		if n.Kind != yaml.SequenceNode {
			el.add(n, "requests: must be a list")
		} else {
			if len(n.Content) == 0 {
				el.add(n, "requests: must not be empty")
			}
			for i, rn := range n.Content {
				ex.Requests = append(ex.Requests, parseRequest(el, rn, fmt.Sprintf("requests[%d]", i)))
			}
		}
	}
	return ex, el.errs
}

func parseSetup(el *errList, n *yaml.Node) Setup {
	var s Setup
	m := mapping(el, n, "setup")
	if m == nil {
		return s
	}
	allowed(el, m, "setup", "allowed_origins", "key", "ip")
	if on := m["allowed_origins"]; on != nil {
		if on.Kind != yaml.SequenceNode {
			el.add(on, "setup.allowed_origins: must be a list of strings")
		} else {
			s.AllowedOrigins = []string{}
			for i, e := range on.Content {
				if v, ok := stringValue(el, e, fmt.Sprintf("setup.allowed_origins[%d]", i)); ok {
					s.AllowedOrigins = append(s.AllowedOrigins, v)
				}
			}
		}
	}
	if kn := m["key"]; kn != nil {
		s.Key, _ = enumValue(el, kn, "setup.key", keyStates)
	}
	if in := m["ip"]; in != nil {
		s.IP, _ = enumValue(el, in, "setup.ip", ipModes)
	}
	return s
}

func parseRequest(el *errList, n *yaml.Node, where string) RequestExpect {
	re := RequestExpect{Line: n.Line, Records: map[string][]Record{}}
	m := mapping(el, n, where)
	if m == nil {
		return re
	}
	keys := append([]string{"file", "response", "items"}, RecordLists...)
	allowed(el, m, where, keys...)
	required(el, n, m, where, "file", "response")
	re.File, _ = stringValue(el, m["file"], where+".file")
	if rn := m["response"]; rn != nil {
		re.Response = parseResponse(el, rn, where+".response")
	}
	if in := m["items"]; in != nil {
		re.HasItems = true
		if in.Kind != yaml.SequenceNode {
			el.add(in, "%s.items: must be a list", where)
		} else {
			for i, it := range in.Content {
				re.Items = append(re.Items, parseItem(el, it, fmt.Sprintf("%s.items[%d]", where, i)))
			}
		}
	}
	for _, list := range RecordLists {
		ln := m[list]
		if ln == nil {
			continue
		}
		lw := where + "." + list
		if ln.Kind != yaml.SequenceNode {
			el.add(ln, "%s: must be a list of records", lw)
			continue
		}
		if len(ln.Content) == 0 {
			el.add(ln, "%s: an empty list must be left out", lw)
		}
		recs := []Record{}
		for i, rn := range ln.Content {
			recs = append(recs, parseRecord(el, list, rn, fmt.Sprintf("%s[%d]", lw, i)))
		}
		re.Records[list] = recs
	}
	return re
}

func parseResponse(el *errList, n *yaml.Node, where string) ResponseExpect {
	var r ResponseExpect
	m := mapping(el, n, where)
	if m == nil {
		return r
	}
	allowed(el, m, where, "status", "body", "id", "detail", "headers")
	required(el, n, m, where, "status", "body")
	if sn := m["status"]; sn != nil {
		if v, ok := intValue(el, sn, where+".status"); ok {
			r.Status = v
			if v < 100 || v > 599 {
				el.add(sn, "%s.status: %d is not an HTTP status", where, v)
			}
		}
	}
	if bn := m["body"]; bn != nil {
		r.Body, _ = enumValue(el, bn, where+".body", bodyKinds)
	}
	if in := m["id"]; in != nil {
		r.ID, r.HasID = stringValue(el, in, where+".id")
		if r.Body != "id" {
			el.add(in, "%s.id: only allowed with body: id", where)
		}
	}
	if dn := m["detail"]; dn != nil {
		if v, ok := scalarValue(el, dn, where+".detail"); ok {
			if _, isStr := v.(string); !isStr {
				el.add(dn, "%s.detail: must be a string or matcher", where)
			} else {
				r.Detail, r.HasDetail = v, true
				checkMatcherString(el, dn, where+".detail", v.(string))
			}
		}
		if r.Body != "error" {
			el.add(dn, "%s.detail: only allowed with body: error", where)
		}
	}
	if hn := m["headers"]; hn != nil {
		hm, order := mappingOrdered(el, hn, where+".headers")
		for _, name := range order {
			vn := hm[name]
			hw := where + ".headers." + name
			v, ok := scalarValue(el, vn, hw)
			if !ok {
				continue
			}
			s, isStr := v.(string)
			if !isStr {
				el.add(vn, "%s: must be a string or matcher (quote numbers)", hw)
				continue
			}
			checkMatcherString(el, vn, hw, s)
			if s == "$header_event_id" || s == "$client_ip" {
				el.add(vn, "%s: %s is not allowed for headers", hw, s)
			}
			r.Headers = append(r.Headers, Field{Name: name, Value: s, Line: vn.Line})
		}
	}
	return r
}

func parseItem(el *errList, n *yaml.Node, where string) ItemExpect {
	it := ItemExpect{Line: n.Line}
	m := mapping(el, n, where)
	if m == nil {
		return it
	}
	allowed(el, m, where, "type", "outcome", "reason")
	required(el, n, m, where, "type", "outcome")
	it.Type, _ = stringValue(el, m["type"], where+".type")
	if on := m["outcome"]; on != nil {
		it.Outcome, _ = enumValue(el, on, where+".outcome", outcomes)
	}
	if rn := m["reason"]; rn != nil {
		it.Reason, _ = stringValue(el, rn, where+".reason")
		if it.Outcome != "" && !contains(reasonKinds, it.Outcome) {
			el.add(rn, "%s.reason: only allowed for filtered, rate_limited and invalid", where)
		}
	}
	return it
}

func parseRecord(el *errList, list string, n *yaml.Node, where string) Record {
	rec := Record{Line: n.Line}
	m, order := mappingOrdered(el, n, where)
	if m == nil {
		return rec
	}
	names := recordFields[list]
	for _, name := range order {
		vn := m[name]
		fw := where + "." + name
		if !contains(names, name) {
			el.add(vn, "%s: unknown record field %q for %s", fw, name, list)
			continue
		}
		v, ok := anyValue(el, vn, fw)
		if !ok {
			continue
		}
		checkFieldValue(el, vn, fw, name, v)
		rec.Fields = append(rec.Fields, Field{Name: name, Value: v, Line: vn.Line})
	}
	return rec
}

// checkFieldValue validates the type of one expected record value.
func checkFieldValue(el *errList, n *yaml.Node, where, name string, v any) {
	if s, ok := v.(string); ok && strings.HasPrefix(s, "$") {
		checkMatcherString(el, n, where, s)
		return
	}
	switch kindOf(name) {
	case kindTime:
		s, ok := v.(string)
		if !ok {
			el.add(n, "%s: must be an RFC 3339 string or a matcher", where)
			return
		}
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			el.add(n, "%s: %q is not RFC 3339", where, s)
		}
	case kindTags:
		m, ok := v.(map[string]any)
		if !ok {
			el.add(n, "%s: must be a map of tag name to value, or a matcher", where)
			return
		}
		for k, tv := range m {
			if s, ok := tv.(string); ok {
				if strings.HasPrefix(s, "$") {
					checkMatcherString(el, n, where+"."+k, s)
				}
				continue
			}
			if !isScalar(tv) {
				el.add(n, "%s.%s: tag values must be scalars", where, k)
			}
		}
	case kindList, kindUnorderedList:
		l, ok := v.([]any)
		if !ok {
			el.add(n, "%s: must be a list or a matcher", where)
			return
		}
		keys := listEntryKeys[name]
		for i, e := range l {
			ew := fmt.Sprintf("%s[%d]", where, i)
			if keys == nil {
				if !isScalar(e) || e == nil {
					el.add(n, "%s: must be a scalar", ew)
				} else if s, ok := e.(string); ok && strings.HasPrefix(s, "$") {
					checkMatcherString(el, n, ew, s)
				}
				continue
			}
			em, ok := e.(map[string]any)
			if !ok {
				el.add(n, "%s: must be a map with keys %s", ew, strings.Join(keys, ", "))
				continue
			}
			for k := range em {
				if !contains(keys, k) {
					el.add(n, "%s: unknown key %q", ew, k)
				}
			}
			for _, k := range keys {
				ev, present := em[k]
				if !present {
					el.add(n, "%s: missing key %q", ew, k)
					continue
				}
				if !isScalar(ev) || ev == nil {
					el.add(n, "%s.%s: must be a scalar", ew, k)
				} else if s, ok := ev.(string); ok && strings.HasPrefix(s, "$") {
					checkMatcherString(el, n, ew+"."+k, s)
				}
			}
		}
	default:
		if v == nil {
			el.add(n, "%s: null is not allowed (use $absent)", where)
		} else if !isScalar(v) {
			el.add(n, "%s: must be a scalar (string, number or bool)", where)
		}
	}
}

// checkMatcherString validates strings that start with "$".
func checkMatcherString(el *errList, n *yaml.Node, where, s string) {
	if !strings.HasPrefix(s, "$") || strings.HasPrefix(s, "$$") {
		return
	}
	if strings.HasPrefix(s, "$re:") {
		if _, err := compileAnchored(s[4:]); err != nil {
			el.add(n, "%s: bad regular expression: %v", where, err)
		}
		return
	}
	if !contains(matcherKeys, s) {
		el.add(n, "%s: unknown matcher %q (write $$ for a literal $)", where, s)
	}
}

func compileAnchored(p string) (*regexp.Regexp, error) { return regexp.Compile(`^(?:` + p + `)$`) }

// --- yaml.Node helpers ---

func mapping(el *errList, n *yaml.Node, where string) map[string]*yaml.Node {
	m, _ := mappingOrdered(el, n, where)
	return m
}

func mappingOrdered(el *errList, n *yaml.Node, where string) (map[string]*yaml.Node, []string) {
	if n == nil {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		el.add(n, "%s: must be a map", where)
		return nil, nil
	}
	m := map[string]*yaml.Node{}
	var order []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			el.add(k, "%s: keys must be strings", where)
			continue
		}
		if _, dup := m[k.Value]; dup {
			el.add(k, "%s: duplicate key %q", where, k.Value)
			continue
		}
		m[k.Value] = v
		order = append(order, k.Value)
	}
	return m, order
}

func allowed(el *errList, m map[string]*yaml.Node, where string, keys ...string) {
	for k, v := range m {
		if !contains(keys, k) {
			el.add(v, "%s: unknown key %q", where, k)
		}
	}
}

func required(el *errList, n *yaml.Node, m map[string]*yaml.Node, where string, keys ...string) {
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			el.add(n, "%s: missing required key %q", where, k)
		}
	}
}

func scalarValue(el *errList, n *yaml.Node, where string) (any, bool) {
	if n.Kind != yaml.ScalarNode {
		el.add(n, "%s: must be a scalar", where)
		return nil, false
	}
	var v any
	if err := n.Decode(&v); err != nil {
		el.add(n, "%s: %v", where, err)
		return nil, false
	}
	return v, true
}

func anyValue(el *errList, n *yaml.Node, where string) (any, bool) {
	switch n.Kind {
	case yaml.ScalarNode:
		return scalarValue(el, n, where)
	case yaml.SequenceNode:
		out := []any{}
		for i, c := range n.Content {
			v, ok := anyValue(el, c, fmt.Sprintf("%s[%d]", where, i))
			if !ok {
				return nil, false
			}
			out = append(out, v)
		}
		return out, true
	case yaml.MappingNode:
		m, order := mappingOrdered(el, n, where)
		out := map[string]any{}
		for _, k := range order {
			v, ok := anyValue(el, m[k], where+"."+k)
			if !ok {
				return nil, false
			}
			out[k] = v
		}
		return out, true
	}
	el.add(n, "%s: anchors and aliases are not supported", where)
	return nil, false
}

func stringValue(el *errList, n *yaml.Node, where string) (string, bool) {
	if n == nil {
		return "", false
	}
	v, ok := scalarValue(el, n, where)
	if !ok {
		return "", false
	}
	s, isStr := v.(string)
	if !isStr {
		el.add(n, "%s: must be a string", where)
		return "", false
	}
	return s, true
}

func intValue(el *errList, n *yaml.Node, where string) (int, bool) {
	v, ok := scalarValue(el, n, where)
	if !ok {
		return 0, false
	}
	i, isInt := v.(int)
	if !isInt {
		el.add(n, "%s: must be an integer", where)
		return 0, false
	}
	return i, true
}

func enumValue(el *errList, n *yaml.Node, where string, values []string) (string, bool) {
	s, ok := stringValue(el, n, where)
	if !ok {
		return "", false
	}
	if !contains(values, s) {
		el.add(n, "%s: %q is not one of %s", where, s, strings.Join(values, ", "))
		return "", false
	}
	return s, true
}

func isScalar(v any) bool {
	switch v.(type) {
	case nil, string, bool, int, int64, uint64, float64:
		return true
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
