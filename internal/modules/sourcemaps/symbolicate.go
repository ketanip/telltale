package sourcemaps

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/ketanip/telltale/internal/modules/ingest"
)

// Symbolication (task 12.2). Symbolicate implements errortracker.Symbolicator: the batch writer's
// processors call it for every event before grouping, outside the writer transaction.
//
// For events of platform javascript or node, every stack frame (exceptions and threads) with a URL
// (abs_path, else filename), lineno and colno is mapped through its source map, found:
//
//  1. by debug ID: debug_meta.images[] of type sourcemap whose code_file is the frame's URL → the
//     source_map file with that debug ID in a bundle uploaded for the event's project;
//  2. else by release: the minified file at the frame's URL ("~/path" or the full URL, with and without
//     the query) in (release, dist), then its Sourcemap header or sourceMappingURL comment (data: URLs
//     too), resolved against the file's URL; without a minified file, "<url>.map".
//
// A mapped frame gets the original abs_path, filename, lineno, colno and context lines (pre_context,
// context_line, post_context from sourcesContent; minified context is dropped when the map has none), and
// data.sourcemap / data.resolved_with / data.symbolicated. The function name is the name the caller's
// frame maps to at its call site (Sentry's heuristic), else the frame keeps its own. in_app is never
// changed. The original stack is kept as raw_stacktrace next to stacktrace, as Sentry does.
//
// Symbolication never fails an event: a missing or broken map leaves the frames as they were and adds a
// Sentry-style processing error to the event's "errors" list (js_no_source, js_invalid_source,
// js_invalid_sourcemap_location, js_symbolication_timeout). Projects with nothing uploaded skip all of it
// after one cached EXISTS query, so events of other projects pay nothing.

// Symbolicate rewrites e's payload (and record top frame) in place. It reports whether any frame changed,
// which selects the grouping version (errortracker.GroupingVersion).
func (s *Service) Symbolicate(ctx context.Context, e *ingest.EventItem) (changed bool) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("symbolication panicked; event kept as sent", "project_id", e.ProjectID, "panic", r)
			changed = false
		}
	}()
	if p := e.Record.Platform; p != "javascript" && p != "node" {
		return false
	}
	if len(e.Payload) == 0 || !s.projectHasFiles(ctx, e.ProjectID) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, s.opt.SymbolicateTimeout)
	defer cancel()

	dec := json.NewDecoder(bytes.NewReader(e.Payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return false
	}
	p := &processor{s: s, ctx: ctx, e: e, debugIDs: map[string][]byte{}, resolved: map[string]*resolution{},
		seenErr: map[string]bool{}}
	for _, d := range e.Record.DebugIDs {
		if id := parseDebugID(d.DebugID); id != nil && d.CodeFile != "" {
			p.debugIDs[d.CodeFile] = id
		}
	}
	for _, holder := range stackHolders(m) {
		if p.stack(holder) {
			changed = true
		}
	}
	if !changed && len(p.errs) == 0 {
		return false
	}
	if len(p.errs) > 0 {
		errs, _ := m["errors"].([]any)
		for _, pe := range p.errs {
			errs = append(errs, pe)
		}
		m["errors"] = errs
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return false
	}
	e.Payload = bytes.TrimRight(buf.Bytes(), "\n")
	if changed {
		e.Record.Frame = topFrame(m)
	}
	return changed
}

// stackHolders returns the objects that carry a "stacktrace": exception values, then thread values.
func stackHolders(m map[string]any) []map[string]any {
	var out []map[string]any
	for _, key := range []string{"exception", "threads"} {
		vals, _ := asMap(m[key])["values"].([]any)
		for _, v := range vals {
			if h, ok := v.(map[string]any); ok && asMap(h["stacktrace"]) != nil {
				out = append(out, h)
			}
		}
	}
	return out
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := strconv.ParseInt(n.String(), 10, 64)
		if err != nil {
			f, ferr := n.Float64()
			if ferr != nil {
				return 0, false
			}
			if f <= 0 || f >= 1<<31 {
				return 0, false
			}
			i = int64(f)
		}
		if i <= 0 || i >= 1<<31 { // range check before the conversion, so it is safe on 32-bit platforms too
			return 0, false
		}
		return int(i), true
	case float64:
		if n <= 0 || n >= 1<<31 {
			return 0, false
		}
		return int(n), true
	case int:
		return n, n > 0 && n < 1<<31
	}
	return 0, false
}

type resolution struct {
	sm     *sourceMap
	mapURL string
	via    string
}

type processor struct {
	s        *Service
	ctx      context.Context
	e        *ingest.EventItem
	debugIDs map[string][]byte
	resolved map[string]*resolution // frame URL → map (nil = none)
	errs     []map[string]any
	seenErr  map[string]bool
	timedOut bool
}

const maxProcessingErrors = 20

func (p *processor) addErr(typ string, fields map[string]any) {
	key := typ
	for _, k := range []string{"url", "source", "row", "column"} {
		if v, ok := fields[k]; ok {
			key += "|" + strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(toString(v), "\n", ""), "|", ""))
		}
	}
	if p.seenErr[key] || len(p.errs) >= maxProcessingErrors {
		return
	}
	p.seenErr[key] = true
	e := map[string]any{"type": typ}
	for k, v := range fields {
		e[k] = v
	}
	p.errs = append(p.errs, e)
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	}
	return ""
}

// stack symbolicates one holder's stacktrace; true when a frame changed.
func (p *processor) stack(holder map[string]any) bool {
	st := asMap(holder["stacktrace"])
	frames, _ := st["frames"].([]any)
	if len(frames) == 0 {
		return false
	}
	out := make([]any, len(frames))
	changed := false
	var caller *token
	for i, fr := range frames {
		out[i] = fr
		f, ok := fr.(map[string]any)
		if !ok {
			caller = nil
			continue
		}
		nf, tok := p.frame(f, caller)
		caller = tok
		if nf != nil {
			out[i] = nf
			changed = true
		}
	}
	if !changed {
		return false
	}
	raw := make(map[string]any, len(st))
	for k, v := range st {
		raw[k] = v
	}
	raw["frames"] = frames
	holder["raw_stacktrace"] = raw
	st["frames"] = out
	return true
}

// uselessNames are caller-site names that say nothing about the called function.
var uselessNames = map[string]bool{"<anonymous>": true, "__webpack_require__": true, "__webpack_modules__": true}

// frame maps one frame. It returns the new frame (nil = unchanged) and its token (for the next, called,
// frame's function name).
func (p *processor) frame(f map[string]any, caller *token) (map[string]any, *token) {
	if d := asMap(f["data"]); d != nil && d["symbolicated"] == true {
		return nil, nil
	}
	frameURL := str(f["abs_path"])
	if frameURL == "" {
		frameURL = str(f["filename"])
	}
	line, okL := toInt(f["lineno"])
	col, okC := toInt(f["colno"])
	if frameURL == "" || !okL || !okC || strings.HasPrefix(frameURL, "<") || strings.HasPrefix(frameURL, "[") {
		return nil, nil
	}
	res := p.resolve(frameURL)
	if res == nil {
		return nil, nil
	}
	tok, ok := res.sm.lookup(line, col)
	if !ok {
		p.addErr("js_invalid_sourcemap_location", map[string]any{"column": col, "row": line, "source": frameURL})
		return nil, nil
	}
	nf := make(map[string]any, len(f)+4)
	for k, v := range f {
		nf[k] = v
	}
	abs := sourceURL(frameURL, res.mapURL, tok.Source)
	nf["abs_path"] = abs
	nf["filename"] = filenameOf(abs)
	nf["lineno"] = tok.Line
	nf["colno"] = tok.Col
	if caller != nil && caller.Name != "" && !uselessNames[caller.Name] {
		nf["function"] = caller.Name
	}
	delete(nf, "pre_context")
	delete(nf, "context_line")
	delete(nf, "post_context")
	if lines, ok := res.sm.sourceLines(tok.Src, tok.Line-5, tok.Line+6); ok {
		var pre, post []any
		first := max(tok.Line-5, 1)
		for i, l := range lines {
			n := first + i
			l = trimLine(l, tok.Col)
			switch {
			case n < tok.Line:
				pre = append(pre, l)
			case n == tok.Line:
				nf["context_line"] = l
			default:
				post = append(post, l)
			}
		}
		if pre != nil {
			nf["pre_context"] = pre
		}
		if post != nil {
			nf["post_context"] = post
		}
	}
	data := map[string]any{}
	for k, v := range asMap(f["data"]) {
		data[k] = v
	}
	data["sourcemap"] = res.mapURL
	data["resolved_with"] = res.via
	data["symbolicated"] = true
	nf["data"] = data
	return nf, &tok
}

// trimLine keeps long (minified-looking) lines readable: at most 150 characters around col.
func trimLine(l string, col int) string {
	const maxLen, half = 150, 70
	r := []rune(l)
	if len(r) <= maxLen {
		return l
	}
	start := max(0, min(col-1-half, len(r)-2*half))
	end := min(len(r), start+2*half)
	out := string(r[start:end])
	if start > 0 {
		out = "{snip} " + out
	}
	if end < len(r) {
		out += " {snip}"
	}
	return out
}

// resolve finds (and caches for this event) the source map of a frame URL.
func (p *processor) resolve(frameURL string) *resolution {
	if r, ok := p.resolved[frameURL]; ok {
		return r
	}
	r := p.find(frameURL)
	p.resolved[frameURL] = r
	return r
}

func (p *processor) ctxErr() bool {
	if p.ctx.Err() != nil {
		if !p.timedOut {
			p.timedOut = true
			p.addErr("js_symbolication_timeout", map[string]any{})
		}
		return true
	}
	return false
}

func (p *processor) find(frameURL string) *resolution {
	if p.ctxErr() {
		return nil
	}
	s, ctx := p.s, p.ctx
	if id := p.debugIDs[frameURL]; id != nil {
		row, ok, err := s.mapByDebugID(ctx, p.e.ProjectID, id)
		if err != nil {
			p.lookupFailed(err)
			return nil
		}
		if ok {
			return p.load(row, frameURL, "debug-id")
		}
	}
	rel, dist := p.e.Record.Release, p.e.Record.Dist
	if rel == "" {
		return nil
	}
	minFile, found, err := s.fileByURL(ctx, p.e.ProjectID, rel, dist, urlCandidates(frameURL))
	if err != nil {
		p.lookupFailed(err)
		return nil
	}
	var refs []string
	if found && minFile.Kind != "source_map" {
		ref := minFile.header("sourcemap")
		if ref == "" {
			ref = minFile.header("x-sourcemap")
		}
		if ref == "" {
			content, err := s.readFile(ctx, minFile.SHA1)
			if err != nil {
				p.addErr("js_no_source", map[string]any{"url": frameURL})
				return nil
			}
			ref = sourceMappingURL(content)
		}
		if ref == "" {
			return nil
		}
		if strings.HasPrefix(ref, "data:") {
			return p.inline(ref, frameURL)
		}
		refs = []string{resolveRef(minFile.URL, ref), resolveRef(frameURL, ref)}
	} else {
		base := frameURL
		if i := strings.IndexAny(base, "?#"); i >= 0 {
			base = base[:i]
		}
		refs = []string{base + ".map"}
	}
	var cands []string
	for _, r := range refs {
		cands = append(cands, urlCandidates(r)...)
	}
	row, ok, err := s.fileByURL(ctx, p.e.ProjectID, rel, dist, dedupe(cands))
	if err != nil {
		p.lookupFailed(err)
		return nil
	}
	if !ok {
		if found {
			p.addErr("js_no_source", map[string]any{"url": refs[0]})
		}
		return nil
	}
	return p.load(row, frameURL, "release")
}

func (p *processor) lookupFailed(err error) {
	if !p.ctxErr() {
		p.s.log.Warn("source map lookup failed", "project_id", p.e.ProjectID, "err", err)
		p.addErr("unknown_error", map[string]any{"value": "source map lookup failed"})
	}
}

func (p *processor) load(row fileRow, frameURL, via string) *resolution {
	sm, err := p.s.loadMap(p.ctx, row.SHA1)
	switch {
	case err == nil:
		return &resolution{sm: sm, mapURL: row.URL, via: via}
	case errors.Is(err, ErrBlobNotFound):
		p.addErr("js_no_source", map[string]any{"url": row.URL})
	case errors.Is(err, errBadMap):
		p.addErr("js_invalid_source", map[string]any{"url": row.URL})
	default:
		if !p.ctxErr() {
			p.s.log.Warn("source map load failed", "project_id", p.e.ProjectID, "url", row.URL, "err", err)
			p.addErr("unknown_error", map[string]any{"value": "source map could not be read", "url": row.URL})
		}
	}
	return nil
}

// inline handles a data: sourceMappingURL.
func (p *processor) inline(ref, frameURL string) *resolution {
	meta, data, ok := strings.Cut(strings.TrimPrefix(ref, "data:"), ",")
	if !ok {
		p.addErr("js_invalid_source", map[string]any{"url": frameURL})
		return nil
	}
	var b []byte
	var err error
	if strings.HasSuffix(meta, ";base64") {
		b, err = base64.StdEncoding.DecodeString(data)
	} else {
		var u string
		u, err = url.PathUnescape(data)
		b = []byte(u)
	}
	if err != nil {
		p.addErr("js_invalid_source", map[string]any{"url": frameURL})
		return nil
	}
	sum := sha1.Sum(b)
	sm, err := p.s.cache.get(hex.EncodeToString(sum[:]), func() (*sourceMap, error) { return parseSourceMap(b) })
	if err != nil {
		p.addErr("js_invalid_source", map[string]any{"url": frameURL})
		return nil
	}
	return &resolution{sm: sm, mapURL: frameURL, via: "release"}
}

// sourceMappingURL finds the //# sourceMappingURL= comment in the tail of a minified file.
func sourceMappingURL(content []byte) string {
	tail := content[max(0, len(content)-4096):]
	for _, marker := range []string{"//# sourceMappingURL=", "//@ sourceMappingURL="} {
		if i := bytes.LastIndex(tail, []byte(marker)); i >= 0 {
			rest := tail[i+len(marker):]
			if j := bytes.IndexAny(rest, " \t\r\n*"); j >= 0 {
				rest = rest[:j]
			}
			return string(rest)
		}
	}
	return ""
}

// urlCandidates lists the stored URLs a frame URL may have been uploaded as.
func urlCandidates(u string) []string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		u = u[:i]
	}
	noQuery := u
	if i := strings.IndexByte(u, '?'); i >= 0 {
		noQuery = u[:i]
	}
	out := []string{u, noQuery}
	if i := strings.Index(u, "://"); i >= 0 {
		rest := u[i+3:]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			pathQ := rest[j:]
			pathOnly := pathQ
			if k := strings.IndexByte(pathOnly, '?'); k >= 0 {
				pathOnly = pathOnly[:k]
			}
			out = append(out, "~"+pathQ, "~"+pathOnly)
		}
	} else if strings.HasPrefix(u, "/") {
		out = append(out, "~"+noQuery)
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0:0]
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// sourceURL is the abs_path of an original source: src resolved against the map's URL. A "~/" map URL
// (bundle uploads) is placed on the frame URL's origin first.
func sourceURL(frameURL, mapURL, src string) string {
	if hasScheme(src) {
		return src
	}
	base := mapURL
	if strings.HasPrefix(base, "~/") || !hasScheme(base) {
		origin := ""
		if i := strings.Index(frameURL, "://"); i >= 0 {
			rest := frameURL[i+3:]
			host := rest
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				host = rest[:j]
			}
			origin = frameURL[:i+3] + host
		}
		switch {
		case strings.HasPrefix(base, "~/") && origin != "":
			base = origin + base[1:]
		case strings.HasPrefix(base, "~/"):
		default:
			base = frameURL
		}
	}
	return resolveRef(base, src)
}

// filenameOf derives a frame filename from an abs_path: the path of http(s) URLs, the part after the
// namespace of bundler URLs (webpack://app/./src/x.ts → ./src/x.ts), otherwise the abs_path.
func filenameOf(abs string) string {
	if i := strings.Index(abs, "://"); i >= 0 {
		scheme, rest := abs[:i], abs[i+3:]
		if scheme == "http" || scheme == "https" {
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				p := rest[j:]
				if k := strings.IndexAny(p, "?#"); k >= 0 {
					p = p[:k]
				}
				return p
			}
			return "/"
		}
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			return rest[j+1:]
		}
		return rest
	}
	return abs
}

// topFrame is ingest's record frame (spec 7.1) recomputed from the symbolicated payload: the last
// in_app frame of the last exception's stack (else the crashed, current or first thread's), else its
// last frame.
func topFrame(m map[string]any) *ingest.FrameInfo {
	var frames []any
	if vals, _ := asMap(m["exception"])["values"].([]any); len(vals) > 0 {
		frames, _ = asMap(asMap(vals[len(vals)-1])["stacktrace"])["frames"].([]any)
	}
	if len(frames) == 0 {
		threads, _ := asMap(m["threads"])["values"].([]any)
		pick := func(flag string) []any {
			for _, t := range threads {
				tm := asMap(t)
				if flag != "" && tm[flag] != true {
					continue
				}
				if f, _ := asMap(tm["stacktrace"])["frames"].([]any); len(f) > 0 {
					return f
				}
			}
			return nil
		}
		for _, flag := range []string{"crashed", "current", ""} {
			if frames = pick(flag); frames != nil {
				break
			}
		}
	}
	if len(frames) == 0 {
		return nil
	}
	var chosen map[string]any
	for i := len(frames) - 1; i >= 0; i-- {
		if f := asMap(frames[i]); f["in_app"] == true {
			chosen = f
			break
		}
	}
	if chosen == nil {
		chosen = asMap(frames[len(frames)-1])
	}
	fi := &ingest.FrameInfo{Filename: str(chosen["filename"]), AbsPath: str(chosen["abs_path"]),
		Module: str(chosen["module"]), Function: str(chosen["function"]), ContextLine: str(chosen["context_line"])}
	if n, ok := toInt(chosen["lineno"]); ok {
		v := int64(n)
		fi.Lineno = &v
	}
	if n, ok := toInt(chosen["colno"]); ok {
		v := int64(n)
		fi.Colno = &v
	}
	if b, ok := chosen["in_app"].(bool); ok {
		fi.InApp = &b
	}
	return fi
}
