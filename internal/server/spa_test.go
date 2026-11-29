package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const testIndex = `<!doctype html><html><head><script>window.__TELLTALE_BASE__ = "/"</script>` +
	`<script type="module" src="/assets/app-1a2b.js"></script><link rel="stylesheet" href="/assets/app-1a2b.css"></head></html>`

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":         {Data: []byte(testIndex)},
		"assets/app-1a2b.js": {Data: []byte("console.log(1)")},
		"favicon.svg":        {Data: []byte("<svg/>")},
	}
}

func spaMux(fsys fstest.MapFS, base string) *http.ServeMux {
	mux := http.NewServeMux()
	// A module route that is more specific than the catch-all.
	mux.HandleFunc("GET /api/v1/ping", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("pong")) })
	SPA(fsys, base)(mux)
	return mux
}

func spaGet(mux http.Handler, p string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
	return rec
}

func TestSPAServesFilesCachesAndFallsBack(t *testing.T) {
	mux := spaMux(testFS(), "http://localhost:7419")

	if rec := spaGet(mux, "/assets/app-1a2b.js"); rec.Code != 200 || rec.Header().Get("Cache-Control") != immutable {
		t.Fatalf("hashed asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := spaGet(mux, "/favicon.svg"); rec.Code != 200 || rec.Header().Get("Cache-Control") != shortCache {
		t.Fatalf("favicon: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	for _, p := range []string{"/", "/index.html", "/issues", "/issues/WEB-SHOP-142", "/sign-in"} {
		rec := spaGet(mux, p)
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(rec.Body.String(), "<!doctype html>") {
			t.Fatalf("%s: %d %q", p, rec.Code, rec.Header().Get("Cache-Control"))
		}
		if !strings.Contains(rec.Body.String(), `"/assets/app-1a2b.js"`) {
			t.Fatalf("%s: root URLs changed without a prefix", p)
		}
	}
	for _, p := range []string{"/assets/missing.js", "/missing.css", "/logo.PNG"} {
		if rec := spaGet(mux, p); rec.Code != 404 {
			t.Fatalf("%s: missing asset must be 404, got %d", p, rec.Code)
		}
	}
	// A release version has dots but is a client-side route, also when opened directly.
	for _, p := range []string{"/releases/web-shop/web-shop%401.4.2", "/releases/api/2.0.0-rc.1"} {
		if rec := spaGet(mux, p); rec.Code != 200 || !strings.Contains(rec.Body.String(), "<html") {
			t.Fatalf("%s: want index.html, got %d", p, rec.Code)
		}
	}
}

func TestSPANeverShadowsServerPaths(t *testing.T) {
	mux := spaMux(testFS(), "http://localhost:7419")
	if rec := spaGet(mux, "/api/v1/ping"); rec.Body.String() != "pong" {
		t.Fatalf("module route shadowed: %q", rec.Body.String())
	}
	for _, p := range []string{"/api/v1/nope", "/api/", "/openapi.json", "/openapi.yaml", "/mcp", "/mcp/sse", "/llms.txt", "/healthz", "/readyz", "/metrics"} {
		if rec := spaGet(mux, p); rec.Code != 404 {
			t.Fatalf("%s must not return the UI: %d", p, rec.Code)
		}
	}
	// A client route that merely starts with a reserved word is still a client route.
	if rec := spaGet(mux, "/mcpfoo"); rec.Code != 200 {
		t.Fatalf("/mcpfoo: %d", rec.Code)
	}
}

func TestSPAPathPrefix(t *testing.T) {
	mux := spaMux(testFS(), "https://example.test/telltale/")

	rec := spaGet(mux, "/telltale/issues")
	body := rec.Body.String()
	if rec.Code != 200 ||
		!strings.Contains(body, `window.__TELLTALE_BASE__ = "/telltale/"`) ||
		!strings.Contains(body, `src="/telltale/assets/app-1a2b.js"`) ||
		!strings.Contains(body, `href="/telltale/assets/app-1a2b.css"`) {
		t.Fatalf("prefix not applied: %d %s", rec.Code, body)
	}
	if rec := spaGet(mux, "/telltale/assets/app-1a2b.js"); rec.Code != 200 {
		t.Fatalf("prefixed asset: %d", rec.Code)
	}
	if rec := spaGet(mux, "/telltale/api/v1/x"); rec.Code != 404 {
		t.Fatalf("prefixed api path must be 404: %d", rec.Code)
	}
	if rec := spaGet(mux, "/issues"); rec.Code != 404 {
		t.Fatalf("outside the prefix must be 404: %d", rec.Code)
	}
}

func TestSPAUnbuilt(t *testing.T) {
	mux := spaMux(fstest.MapFS{".gitkeep": {}}, "http://localhost:7419")
	rec := spaGet(mux, "/issues")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "make build") {
		t.Fatalf("unbuilt: %d %q", rec.Code, rec.Body.String())
	}
}
