package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// SPA serves the embedded web UI (task 6.4): a Route for Config.Routes.
//
//   - A file that exists in fsys is served as is. Vite names files under assets/ with a content hash, so
//     they get a one-year immutable Cache-Control; other files (favicon) get an hour.
//   - index.html is never cached (Cache-Control: no-cache), so a new release is picked up at the next load.
//   - Any other path without a file extension is a client-side route and gets index.html (the router takes
//     over). A path with an extension that does not exist is a real 404, not HTML.
//   - It never shadows the server's own paths: /api/, /openapi.*, /mcp, /llms.txt, /healthz, /readyz and
//     /metrics (below the url's path prefix) answer 404 here if nothing else claimed them.
//
// baseURL is `url` from telltale.yml (config.BaseURL()). When it has a path (https://host/telltale) the UI
// lives below it: only paths under the prefix are served, and index.html is rewritten so the asset URLs and
// the router's base path (window.__TELLTALE_BASE__) carry the prefix. With no built UI (only .gitkeep) every
// request gets a short 503 page explaining how to build it.
//
// Mount it last or in any order: the mux prefers the more specific patterns the other modules register.
func SPA(fsys fs.FS, baseURL string) Route {
	h, prefix := newSPA(fsys, baseURL)
	return func(mux *http.ServeMux) {
		// Method-less on purpose: "GET /" would conflict with method-less patterns such as ingest's
		// /api/{project_id}/envelope/ (neither is more specific). ServeHTTP answers only GET and HEAD.
		mux.Handle(prefix+"/", h)
	}
}

var reserved = []string{"/api/", "/openapi", "/mcp", "/llms.txt", "/healthz", "/readyz", "/metrics", "/__conformance/"}

const (
	baseToken  = `window.__TELLTALE_BASE__ = "/"`
	immutable  = "public, max-age=31536000, immutable"
	shortCache = "public, max-age=3600"
)

var rootURLAttr = regexp.MustCompile(`(href|src)="/`)

type spa struct {
	fsys   fs.FS
	prefix string
	index  []byte // index.html with the prefix applied; nil = UI not built
	csp    string // Content-Security-Policy of index.html (inline scripts allowed by hash)
}

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// indexCSP is the UI's Content-Security-Policy (S4): everything from this server only, inline <script>
// blocks of index.html (the base-path snippet) allowed by their SHA-256, inline style attributes allowed
// (React style props, syntax highlighting), images also from data: and blob: URLs, no plugins, no framing,
// and forms and <base> limited to this server.
func indexCSP(index []byte) string {
	script := "'self'"
	for _, m := range inlineScript.FindAllSubmatch(index, -1) {
		sum := sha256.Sum256(m[1])
		script += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return "default-src 'self'; script-src " + script + "; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; " +
		"base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
}

func newSPA(fsys fs.FS, baseURL string) (*spa, string) {
	prefix := ""
	if u, err := url.Parse(baseURL); err == nil {
		prefix = strings.TrimRight(u.Path, "/")
	}
	s := &spa{fsys: fsys, prefix: prefix}
	if raw, err := fs.ReadFile(fsys, "index.html"); err == nil {
		s.index = applyPrefix(raw, prefix)
		s.csp = indexCSP(s.index)
	}
	return s, prefix
}

// applyPrefix points the document's root-relative URLs and the runtime base at prefix ("" = unchanged).
func applyPrefix(raw []byte, prefix string) []byte {
	if prefix == "" {
		return raw
	}
	raw = bytes.Replace(raw, []byte(baseToken), []byte(`window.__TELLTALE_BASE__ = "`+prefix+`/"`), 1)
	return rootURLAttr.ReplaceAll(raw, []byte(`$1="`+prefix+`/`))
}

func (s *spa) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, s.prefix)
	if rel == "" || rel[0] != '/' {
		http.NotFound(w, r)
		return
	}
	// Reserved paths belong to the server, not the UI: 404 for any method (e.g. /__conformance/ when the
	// test-only endpoints are off).
	for _, p := range reserved {
		if rel == p || strings.HasPrefix(rel, p) && (strings.HasSuffix(p, "/") || rel[len(p)] == '/' || rel[len(p)] == '.') {
			http.NotFound(w, r)
			return
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.index == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("The web UI is not built into this binary. Run `make build` (or `make build-web`, then `make build-go`).\n"))
		return
	}

	name := strings.TrimPrefix(path.Clean(rel), "/")
	if name == "" || name == "index.html" {
		s.serveIndex(w, r)
		return
	}
	if data, err := fs.ReadFile(s.fsys, name); err == nil {
		cc := shortCache
		if strings.HasPrefix(name, "assets/") {
			cc = immutable
		}
		w.Header().Set("Cache-Control", cc)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		// A directory (assets) or an unreadable entry: not a file.
		if isAssetPath(name) {
			http.NotFound(w, r)
			return
		}
	}
	if isAssetPath(name) {
		http.NotFound(w, r) // a missing asset must not come back as HTML
		return
	}
	s.serveIndex(w, r) // a client-side route
}

// staticExt are file types the UI build produces or a browser asks for. A missing path with one of these
// extensions is a 404; any other dot (a release version such as /releases/web/app@1.4.2) is a client route.
var staticExt = map[string]bool{".js": true, ".mjs": true, ".css": true, ".map": true, ".json": true, ".html": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".svg": true, ".ico": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".txt": true, ".xml": true, ".webmanifest": true, ".wasm": true}

func isAssetPath(name string) bool {
	return strings.HasPrefix(name, "assets/") || staticExt[strings.ToLower(path.Ext(name))]
}

func (s *spa) serveIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", s.csp)
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(s.index))
}
