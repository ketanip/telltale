package runner

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// SDKs are the fixture groups, in run order.
var SDKs = []string{"python", "node", "browser"}

// Fixture is one scenario directory.
type Fixture struct {
	SDK      string
	Name     string
	Dir      string
	Requests []*RequestFile
	Expect   *Expect // nil when expect.yml is missing or invalid
}

// Scenario is "<sdk>/<name>".
func (f *Fixture) Scenario() string { return f.SDK + "/" + f.Name }

// RequestFile is one captured request (request*.json + body*.bin).
type RequestFile struct {
	Name     string // request.json, request-2.json, ...
	BodyName string
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte

	// Envelope is the decoded envelope header and item types; nil for an empty body or when decoding
	// failed (DecodeErr says why).
	Envelope  *EnvelopeInfo
	DecodeErr error
}

// EnvelopeInfo is what the runner itself reads from a request body.
type EnvelopeInfo struct {
	Header    map[string]any
	EventID   string   // envelope header event_id, normalised (lowercase, no dashes); "" when absent
	ItemTypes []string // item header types, in envelope order
}

type requestJSON struct {
	Method   string              `json:"method"`
	Path     string              `json:"path"`
	RawQuery string              `json:"raw_query"`
	Headers  map[string][]string `json:"headers"`
}

var requestFileRE = regexp.MustCompile(`^request(?:-(\d+))?\.json$`)

// LoadFixtures finds every fixture under root (test/conformance/fixtures), loads its requests and parses and
// validates its expect.yml. It returns all fixtures found and every error (schema, missing files, drift
// between expect.yml and the captured requests), so all problems are reported at once.
func LoadFixtures(root string) ([]*Fixture, []string) {
	var fixtures []*Fixture
	var errs []string
	for _, sdk := range SDKs {
		entries, err := os.ReadDir(filepath.Join(root, sdk))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", filepath.Join(root, sdk), err))
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), "_") || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			fx := &Fixture{SDK: sdk, Name: e.Name(), Dir: filepath.Join(root, sdk, e.Name())}
			errs = append(errs, loadRequests(fx)...)
			ep := filepath.Join(fx.Dir, "expect.yml")
			if _, err := os.Stat(ep); err != nil {
				errs = append(errs, fmt.Sprintf("%s: missing expect.yml (every fixture needs one)", fx.Dir))
			} else {
				ex, perrs := ParseExpectFile(ep)
				errs = append(errs, perrs...)
				if len(perrs) == 0 {
					verrs := Validate(fx, ex)
					errs = append(errs, verrs...)
					if len(verrs) == 0 {
						fx.Expect = ex
					}
				}
			}
			fixtures = append(fixtures, fx)
		}
	}
	return fixtures, errs
}

func loadRequests(fx *Fixture) []string {
	entries, err := os.ReadDir(fx.Dir)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", fx.Dir, err)}
	}
	type numbered struct {
		n    int
		name string
	}
	var files []numbered
	for _, e := range entries {
		m := requestFileRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n := 1
		if m[1] != "" {
			n, _ = strconv.Atoi(m[1])
		}
		files = append(files, numbered{n, e.Name()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].n < files[j].n })
	var errs []string
	if len(files) == 0 {
		errs = append(errs, fmt.Sprintf("%s: no request*.json files", fx.Dir))
	}
	for _, f := range files {
		rf, err := loadRequest(fx.Dir, f.name)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		fx.Requests = append(fx.Requests, rf)
	}
	return errs
}

func loadRequest(dir, name string) (*RequestFile, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	var rj requestJSON
	if err := json.Unmarshal(raw, &rj); err != nil {
		return nil, fmt.Errorf("%s: %v", filepath.Join(dir, name), err)
	}
	bodyName := "body" + strings.TrimSuffix(strings.TrimPrefix(name, "request"), ".json") + ".bin"
	body, err := os.ReadFile(filepath.Join(dir, bodyName))
	if err != nil {
		return nil, fmt.Errorf("%s: missing %s: %v", filepath.Join(dir, name), bodyName, err)
	}
	rf := &RequestFile{Name: name, BodyName: bodyName, Method: rj.Method, Path: rj.Path, RawQuery: rj.RawQuery,
		Header: http.Header{}, Body: body}
	for k, vs := range rj.Headers {
		for _, v := range vs {
			rf.Header.Add(k, v)
		}
	}
	if len(body) > 0 {
		rf.Envelope, rf.DecodeErr = DecodeEnvelope(rf.Header.Get("Content-Encoding"), body)
	}
	return rf, nil
}

// PublicKey returns the sentry_key the request authenticates with (X-Sentry-Auth, Authorization, then query),
// or "" when it has none.
func (r *RequestFile) PublicKey() string {
	for _, h := range []string{"X-Sentry-Auth", "Authorization"} {
		if k := keyFromAuthHeader(r.Header.Get(h)); k != "" {
			return k
		}
	}
	q, _ := url.ParseQuery(r.RawQuery)
	return q.Get("sentry_key")
}

func keyFromAuthHeader(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 7 || !strings.EqualFold(v[:7], "sentry ") {
		return ""
	}
	for _, part := range strings.Split(v[7:], ",") {
		name, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.TrimSpace(name) == "sentry_key" {
			return strings.Trim(strings.TrimSpace(val), `"`)
		}
	}
	return ""
}

var projectPathRE = regexp.MustCompile(`/api/(\d+)/envelope/?$`)

// ProjectID returns the project id in the request path, or 0.
func (r *RequestFile) ProjectID() int64 {
	m := projectPathRE.FindStringSubmatch(r.Path)
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id
}

// ErrNoBrotli is returned for br bodies: the module has no brotli decoder dependency (yet).
var ErrNoBrotli = errors.New("no brotli decoder available to the runner")

// BrotliReader decodes brotli. It is nil until a brotli package is available in go.mod; set it from a
// file that imports one (the ingest decoder dependency) to let the runner read br bodies itself.
var BrotliReader func(io.Reader) io.Reader

// DecodeEnvelope decompresses a body per Content-Encoding (with gzip sniffing) and reads the envelope header
// and item types. It is the runner's own minimal parser, independent of ingest.
func DecodeEnvelope(contentEncoding string, body []byte) (*EnvelopeInfo, error) {
	data, err := decodeBody(contentEncoding, body)
	if err != nil {
		return nil, err
	}
	return parseEnvelope(data)
}

func decodeBody(contentEncoding string, body []byte) ([]byte, error) {
	var encs []string
	for _, e := range strings.Split(contentEncoding, ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" && e != "identity" {
			encs = append(encs, e)
		}
	}
	if len(encs) == 0 && len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		encs = []string{"gzip"}
	}
	data := body
	for i := len(encs) - 1; i >= 0; i-- {
		var r io.Reader
		switch encs[i] {
		case "gzip", "x-gzip":
			gr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, fmt.Errorf("gzip: %w", err)
			}
			r = gr
		case "deflate":
			if zr, err := zlib.NewReader(bytes.NewReader(data)); err == nil {
				r = zr
			} else {
				r = flate.NewReader(bytes.NewReader(data))
			}
		case "br":
			if BrotliReader == nil {
				return nil, ErrNoBrotli
			}
			r = BrotliReader(bytes.NewReader(data))
		default:
			return nil, fmt.Errorf("unsupported content encoding %q", encs[i])
		}
		out, err := io.ReadAll(r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", encs[i], err)
		}
		data = out
	}
	return data, nil
}

func parseEnvelope(data []byte) (*EnvelopeInfo, error) {
	br := bufio.NewReader(bytes.NewReader(data))
	line, err := br.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	env := &EnvelopeInfo{}
	if err := json.Unmarshal(bytes.TrimSpace(line), &env.Header); err != nil {
		return nil, fmt.Errorf("envelope header: %w", err)
	}
	if id, ok := env.Header["event_id"].(string); ok {
		env.EventID = NormalizeID(id)
	}
	for {
		hl, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(hl)
		if len(trimmed) == 0 {
			if err != nil {
				break
			}
			continue
		}
		var ih struct {
			Type   string `json:"type"`
			Length *int64 `json:"length"`
		}
		if jerr := json.Unmarshal(trimmed, &ih); jerr != nil {
			return nil, fmt.Errorf("item header %d: %w", len(env.ItemTypes), jerr)
		}
		env.ItemTypes = append(env.ItemTypes, ih.Type)
		if ih.Length != nil {
			if _, cerr := io.CopyN(io.Discard, br, *ih.Length); cerr != nil {
				return nil, fmt.Errorf("item %d payload: %w", len(env.ItemTypes)-1, cerr)
			}
			if b, perr := br.Peek(1); perr == nil && b[0] == '\n' {
				_, _ = br.ReadByte()
			}
		} else if _, perr := br.ReadBytes('\n'); perr != nil {
			break
		}
		if err != nil {
			break
		}
	}
	return env, nil
}

// NormalizeID lowercases an id and removes dashes (event_id, check_in_id, sid).
func NormalizeID(s string) string { return strings.ToLower(strings.ReplaceAll(s, "-", "")) }

// Validate checks an expect.yml against its fixture directory: scenario name, one entry per request file
// in file order, OPTIONS entries, the items rule, the count rule, and the item list against the captured
// envelope (the drift check).
func Validate(fx *Fixture, ex *Expect) []string {
	var errs []string
	add := func(line int, format string, a ...any) {
		errs = append(errs, fmt.Sprintf("%s:%d: %s", ex.Path, line, fmt.Sprintf(format, a...)))
	}
	if ex.Scenario != fx.Scenario() {
		add(1, "scenario: %q must equal the directory %q", ex.Scenario, fx.Scenario())
	}
	if len(ex.Requests) != len(fx.Requests) {
		var names []string
		for _, r := range fx.Requests {
			names = append(names, r.Name)
		}
		add(1, "requests: %d entries, but the fixture has %d request files (%s)", len(ex.Requests),
			len(fx.Requests), strings.Join(names, ", "))
	}
	for i, re := range ex.Requests {
		where := fmt.Sprintf("requests[%d]", i)
		if i < len(fx.Requests) && re.File != fx.Requests[i].Name {
			add(re.Line, "%s.file: %q, but file %d in order is %q", where, re.File, i+1, fx.Requests[i].Name)
		}
		var rf *RequestFile
		for _, r := range fx.Requests {
			if r.Name == re.File {
				rf = r
			}
		}
		if rf == nil {
			add(re.Line, "%s.file: %q does not exist in %s", where, re.File, fx.Dir)
			continue
		}
		hasRecords := len(re.Records) > 0
		if rf.Method == http.MethodOptions {
			if re.HasItems || hasRecords {
				add(re.Line, "%s: an OPTIONS preflight entry has only `response`", where)
			}
			continue
		}
		status := re.Response.Status
		if status != 200 {
			if re.HasItems || hasRecords {
				add(re.Line, "%s: `items` and records are not allowed when status is %d", where, status)
			}
			continue
		}
		if !re.HasItems {
			add(re.Line, "%s: `items` is required when status is 200", where)
			continue
		}
		kept := map[string]int{}
		for j, it := range re.Items {
			if it.Outcome == "kept" {
				list := ListForItemType(it.Type)
				if list == "" {
					add(it.Line, "%s.items[%d]: type %q cannot be kept (not a handled type)", where, j, it.Type)
					continue
				}
				kept[list]++
			}
		}
		for _, list := range RecordLists {
			recs, written := re.Records[list]
			switch {
			case written && kept[list] == 0:
				add(re.Line, "%s.%s: no kept item of that type in items", where, list)
			case list == "session_aggregates":
				// one record per bucket: the count is only known after parsing the payload
				if !written && kept[list] > 0 {
					add(re.Line, "%s.session_aggregates: required (one record per bucket) for the kept sessions item", where)
				}
			case len(recs) != kept[list]:
				add(re.Line, "%s.%s: %d records, but items has %d kept", where, list, len(recs), kept[list])
			}
		}
		if rf.Envelope != nil {
			types := rf.Envelope.ItemTypes
			if len(types) != len(re.Items) {
				add(re.Line, "%s.items: %d entries, but the captured envelope has %d items (%s)", where,
					len(re.Items), len(types), strings.Join(types, ", "))
			} else {
				for j, it := range re.Items {
					if it.Type != types[j] {
						add(it.Line, "%s.items[%d].type: %q, but the captured item is %q", where, j, it.Type, types[j])
					}
				}
			}
		}
	}
	return errs
}
