// Command capture is a tiny HTTP server that records every request it receives
// (method, path, query, headers and the raw body bytes) as fixture files.
// It is a test tool for the conformance suite and is never used in production.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

type recorded struct {
	Method   string              `json:"method"`
	Path     string              `json:"path"`
	RawQuery string              `json:"raw_query"`
	Headers  map[string][]string `json:"headers"`
}

type server struct {
	mu       sync.Mutex
	out      string
	sdk      string
	scenario string
	counts   map[string]int
}

var eventIDRe = regexp.MustCompile(`^\s*\{[^\n]*?"event_id"\s*:\s*"([0-9a-fA-F]{32})"`)

func (s *server) cors(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "*")
	h.Set("Access-Control-Expose-Headers", "x-sentry-error, x-sentry-rate-limits, retry-after")
	h.Set("Access-Control-Max-Age", "3600")
}

func (s *server) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/__scenario" && r.Method == http.MethodPost {
		s.mu.Lock()
		s.sdk, s.scenario = r.URL.Query().Get("sdk"), r.URL.Query().Get("name")
		s.mu.Unlock()
		fmt.Fprintf(os.Stderr, "scenario -> %s/%s\n", s.sdk, s.scenario)
		w.WriteHeader(http.StatusOK)
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	dir := filepath.Join(s.out, s.sdk, s.scenario)
	s.counts[dir]++
	n := s.counts[dir]
	s.mu.Unlock()
	_ = os.MkdirAll(dir, 0o755)
	reqName, bodyName := "request.json", "body.bin"
	if n > 1 {
		reqName, bodyName = fmt.Sprintf("request-%d.json", n), fmt.Sprintf("body-%d.bin", n)
	}
	hdr := map[string][]string(r.Header.Clone())
	if r.Host != "" {
		hdr["Host"] = []string{r.Host}
	}
	var meta bytes.Buffer
	enc := json.NewEncoder(&meta)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(recorded{r.Method, r.URL.Path, r.URL.RawQuery, hdr})
	_ = os.WriteFile(filepath.Join(dir, reqName), meta.Bytes(), 0o644)
	_ = os.WriteFile(filepath.Join(dir, bodyName), body, 0o644)

	s.cors(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	id := "00000000000000000000000000000000"
	if m := eventIDRe.FindSubmatch(firstLine(body)); m != nil {
		id = string(m[1])
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `{"id":%q}`, id)
}

// firstLine returns the envelope header line. Compressed bodies simply won't match.
func firstLine(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[:i]
	}
	return b
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	out := flag.String("out", "fixtures", "output directory")
	sdk := flag.String("sdk", "unknown", "initial sdk name")
	scenario := flag.String("scenario", "default", "initial scenario name")
	flag.Parse()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("PORT=%d\n", ln.Addr().(*net.TCPAddr).Port)
	s := &server{out: *out, sdk: *sdk, scenario: *scenario, counts: map[string]int{}}
	_ = http.Serve(ln, http.HandlerFunc(s.handle))
}
