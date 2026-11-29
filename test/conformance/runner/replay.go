package runner

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// hopByHop are headers the replayer leaves to the HTTP client (EXPECT_FORMAT.md 2: only Host is rewritten;
// framing headers follow the body).
var hopByHop = map[string]bool{
	"Host": true, "Content-Length": true, "Transfer-Encoding": true, "Connection": true, "Keep-Alive": true,
	"Proxy-Connection": true, "Te": true, "Trailer": true, "Upgrade": true,
}

// NewFixtureClient returns an HTTP client that sends one fixture's requests over a single connection, in
// order, and does not add Accept-Encoding or User-Agent on its own.
func NewFixtureClient() *http.Client {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxConnsPerHost:     1,
		MaxIdleConnsPerHost: 1,
		DisableCompression:  true,
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Response is what the replayer saw.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Replay sends one captured request to baseURL (scheme://host:port) with the exact method, path, query,
// headers and body bytes. A request captured without Content-Length is sent chunked, like @sentry/node.
func Replay(c *http.Client, baseURL string, rf *RequestFile, extra http.Header) (*Response, error) {
	u := strings.TrimRight(baseURL, "/") + rf.Path
	if rf.RawQuery != "" {
		u += "?" + rf.RawQuery
	}
	var body io.Reader = http.NoBody
	if len(rf.Body) > 0 {
		if rf.Header.Get("Content-Length") != "" {
			body = bytes.NewReader(rf.Body)
		} else {
			body = io.NopCloser(bytes.NewReader(rf.Body)) // unknown length: chunked
		}
	}
	req, err := http.NewRequest(rf.Method, u, body)
	if err != nil {
		return nil, err
	}
	if len(rf.Body) > 0 && rf.Header.Get("Content-Length") != "" {
		req.ContentLength = int64(len(rf.Body))
	}
	for k, vs := range rf.Header {
		if hopByHop[http.CanonicalHeaderKey(k)] {
			continue
		}
		req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = []string{""} // the SDK sent none; keep Go from adding its own
	}
	for k, vs := range extra {
		req.Header[k] = vs
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var rb io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		if gr, gerr := gzip.NewReader(resp.Body); gerr == nil {
			rb = gr
		}
	}
	data, err := io.ReadAll(io.LimitReader(rb, 1<<20))
	if err != nil {
		return nil, err
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}
