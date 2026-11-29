package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"
)

func gunzipMaybe(b []byte) ([]byte, error) {
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		return b, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// readers call the management API the way the issue list and issue pages do.
type readers struct {
	mu   sync.Mutex
	lat  map[string][]time.Duration
	errs map[string]int
	wg   sync.WaitGroup
}

// readOps are the UI-style reads; {issue} is filled from the last list.
var readOps = []struct{ name, path string }{
	{"list", "/api/v1/issues?query=" + url.QueryEscape("is:unresolved") + "&limit=25"},
	{"search_text", "/api/v1/issues?query=" + url.QueryEscape(`is:unresolved "card declined"`) + "&limit=25"},
	{"search_tags", "/api/v1/issues?query=" + url.QueryEscape("level:error environment:production") + "&project=lt-python&limit=25"},
	{"sort_freq", "/api/v1/issues?sort=freq&limit=25"},
	{"counts", "/api/v1/issues/counts"},
	{"facets", "/api/v1/issues/facets?project=lt-node"},
	{"issue", "/api/v1/issues/{issue}"},
	{"issue_facets", "/api/v1/issues/{issue}/facets"},
	{"issue_events", "/api/v1/issues/{issue}/events?limit=25"},
	{"latest_event", "/api/v1/issues/{issue}/events/latest"},
}

func startReaders(st *state, n int, pause time.Duration, stopAt time.Time) *readers {
	rd := &readers{lat: map[string][]time.Duration{}, errs: map[string]int{}}
	tr := &http.Transport{MaxIdleConnsPerHost: n + 2, DisableCompression: true}
	c := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	for i := 0; i < n; i++ {
		rd.wg.Add(1)
		go func(i int) {
			defer rd.wg.Done()
			rng := rand.New(rand.NewPCG(uint64(i)+99, uint64(time.Now().UnixNano())))
			var ids []string
			for k := rng.IntN(len(readOps)); time.Now().Before(stopAt); k++ {
				op := readOps[k%len(readOps)]
				path := op.path
				if bytes.Contains([]byte(path), []byte("{issue}")) {
					if len(ids) == 0 {
						continue
					}
					path = string(bytes.ReplaceAll([]byte(path), []byte("{issue}"), []byte(ids[rng.IntN(len(ids))])))
				}
				req, _ := http.NewRequest(http.MethodGet, st.URL+path, nil)
				req.Header.Set("Authorization", "Bearer "+st.Token)
				t0 := time.Now()
				resp, err := c.Do(req)
				if err != nil {
					rd.note(op.name, 0, false)
					continue
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				ok := resp.StatusCode == http.StatusOK
				rd.note(op.name, time.Since(t0), ok)
				if ok && (op.name == "list" || op.name == "sort_freq") {
					var out struct {
						Issues []struct {
							ID json.Number `json:"id"`
						} `json:"issues"`
					}
					if json.Unmarshal(body, &out) == nil && len(out.Issues) > 0 {
						ids = ids[:0]
						for _, is := range out.Issues {
							ids = append(ids, is.ID.String())
						}
					}
				}
				if pause > 0 {
					time.Sleep(pause)
				}
			}
		}(i)
	}
	return rd
}

func (rd *readers) note(op string, d time.Duration, ok bool) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if !ok {
		rd.errs[op]++
		return
	}
	rd.lat[op] = append(rd.lat[op], d)
}

func (rd *readers) wait() { rd.wg.Wait() }

func (rd *readers) summary() map[string]any {
	out := map[string]any{}
	for _, op := range readOps {
		l := rd.lat[op.name]
		sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
		out[op.name] = map[string]any{"n": len(l), "errors": rd.errs[op.name],
			"p50_ms": ms(pct(l, .5)), "p95_ms": ms(pct(l, .95)), "p99_ms": ms(pct(l, .99))}
	}
	return out
}

func (rd *readers) print() {
	fmt.Println("   reads:")
	for _, op := range readOps {
		l := rd.lat[op.name]
		sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
		fmt.Printf("     %-13s n=%-6d err=%-4d p50 %7.2f ms  p95 %7.2f ms  p99 %7.2f ms\n", op.name, len(l), rd.errs[op.name],
			ms(pct(l, .5)), ms(pct(l, .95)), ms(pct(l, .99)))
	}
}
