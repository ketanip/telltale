package ingest

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"net/http"
	"strings"
	"testing"
)

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func zl(b []byte) []byte {
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func rawDeflate(b []byte) []byte {
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.BestCompression)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func eventEnvelope() []byte {
	return envelope(`{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc"}`, `{"type":"event"}`, `{"message":"hello","level":"info"}`)
}

func TestContentEncodings(t *testing.T) {
	env := eventEnvelope()
	multi := gz(gz(env))
	tests := []struct {
		name     string
		encoding string
		body     []byte
		status   int
	}{
		{"none", "", env, 200},
		{"identity", "identity", env, 200},
		{"gzip", "gzip", gz(env), 200},
		{"x-gzip uppercase with spaces", "  X-GZIP ", gz(env), 200},
		{"gzip multi-member", "gzip", append(gz(env[:20]), gz(env[20:])...), 200},
		{"deflate zlib", "deflate", zl(env), 200},
		{"deflate raw", "deflate", rawDeflate(env), 200},
		{"two layers", "gzip, gzip", multi, 200},
		{"three layers", "gzip, gzip, gzip", gz(multi), 415},
		{"unknown", "compress", env, 415},
		{"sniffed gzip without header", "", gz(env), 200},
		{"corrupt gzip", "gzip", append(gz(env)[:10], 0xff, 0xff, 0xff), 400},
		{"not gzip at all", "gzip", env, 400},
		{"truncated gzip", "gzip", gz(env)[:len(gz(env))-6], 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			h := authHdr()
			if tc.encoding != "" {
				h["Content-Encoding"] = tc.encoding
			}
			w := e.post("/api/1/envelope/", h, tc.body)
			if w.Code != tc.status {
				t.Fatalf("status %d (%s), want %d", w.Code, w.Body.String(), tc.status)
			}
			switch tc.status {
			case 415:
				if w.Header().Get("X-Sentry-Error") != "unsupported content encoding" {
					t.Fatalf("detail %q", w.Header().Get("X-Sentry-Error"))
				}
			case 400:
				if w.Header().Get("X-Sentry-Error") != "invalid compression" {
					t.Fatalf("detail %q", w.Header().Get("X-Sentry-Error"))
				}
			}
		})
	}
}

func TestDecompressionBomb(t *testing.T) {
	// 50 MiB of zeros compresses to ~50 KiB; the envelope limit is set to 1 MiB.
	big := append([]byte("{}\n{\"type\":\"attachment\",\"length\":52428800}\n"), make([]byte, 50<<20)...)
	bomb := gz(big)
	e := newEnv(t, func(_ *Deps, o *Options) { o.MaxEnvelopeSize = 1 << 20 })
	h := authHdr()
	h["Content-Encoding"] = "gzip"
	w := e.post("/api/1/envelope/", h, bomb)
	if w.Code != http.StatusRequestEntityTooLarge || w.Header().Get("X-Sentry-Error") != "envelope too large" {
		t.Fatalf("status %d %q", w.Code, w.Header().Get("X-Sentry-Error"))
	}
	if w.Header().Get("Connection") != "close" {
		t.Fatal("connection not closed after bomb")
	}
}

func TestBodyLimits(t *testing.T) {
	env := envelope(`{}`, `{"type":"attachment","length":2000}`, strings.Repeat("a", 2000))
	e := newEnv(t, func(_ *Deps, o *Options) { o.MaxBodySize = 1000 })
	// Content-Length checked before reading.
	w := e.post("/api/1/envelope/", authHdr(), env)
	if w.Code != 413 || w.Header().Get("X-Sentry-Error") != "body too large" {
		t.Fatalf("content-length: status %d %q", w.Code, w.Header().Get("X-Sentry-Error"))
	}
	// Chunked (no Content-Length): enforced while reading.
	r, _ := http.NewRequest(http.MethodPost, "/api/1/envelope/", bytes.NewReader(env))
	r.ContentLength = -1
	r.Header.Set("X-Sentry-Auth", authHdr()["X-Sentry-Auth"])
	w = e.do(r)
	if w.Code != 413 || w.Header().Get("X-Sentry-Error") != "body too large" {
		t.Fatalf("chunked: status %d %q", w.Code, w.Header().Get("X-Sentry-Error"))
	}
}

func TestParseContentEncoding(t *testing.T) {
	got, err := parseContentEncoding([]string{"gzip, deflate"})
	if err != nil || strings.Join(got, ",") != "deflate,gzip" {
		t.Fatalf("got %v %v, want reverse order", got, err)
	}
	if got, err := parseContentEncoding([]string{"identity"}); err != nil || len(got) != 0 {
		t.Fatalf("identity: %v %v", got, err)
	}
}
