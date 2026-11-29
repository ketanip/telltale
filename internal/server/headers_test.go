package server

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// S4 (security review 2026-11-29): index.html carries a CSP that allows its inline base-path script by hash
// (also under a path prefix, where the script text changes), and every response the common headers.
func TestIndexCSPAndSecurityHeaders(t *testing.T) {
	for _, c := range []struct{ base, script string }{
		{"http://localhost:7419", `window.__TELLTALE_BASE__ = "/"`},
		{"https://example.com/telltale", `window.__TELLTALE_BASE__ = "/telltale/"`},
	} {
		h := SecurityHeaders(spaMux(testFS(), c.base), strings.HasPrefix(c.base, "https://"))
		p := strings.TrimPrefix(c.base, "http://localhost:7419")
		p = strings.TrimPrefix(p, "https://example.com") + "/"
		rec := spaGet(h, p)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
		sum := sha256.Sum256([]byte(c.script))
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self' 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") ||
			!strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "object-src 'none'") {
			t.Errorf("%s CSP = %q", c.base, csp)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s headers = %v", c.base, rec.Header())
		}
		if hsts := rec.Header().Get("Strict-Transport-Security"); (hsts != "") != strings.HasPrefix(c.base, "https://") {
			t.Errorf("%s HSTS = %q", c.base, hsts)
		}
	}
	// Assets get the common headers but no page CSP.
	rec := spaGet(SecurityHeaders(spaMux(testFS(), "http://localhost:7419"), false), "/assets/app-1a2b.js")
	if rec.Header().Get("Content-Security-Policy") != "" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("asset headers = %v", rec.Header())
	}
}
