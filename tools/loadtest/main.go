// Command loadtest is a development tool (task 13.1, docs/performance/P2.md): it replays real Sentry SDK
// envelopes from test/conformance/fixtures against a running `telltale serve` with many concurrent clients,
// varying event ids and grouping (a few hot issues plus a long tail of new ones), and reports throughput,
// latency percentiles, status codes and the server's /metrics deltas. Optional readers call the
// management API like the UI does while ingest runs.
//
// It is not part of the binary and is never run in production; flags are fine here.
//
//	go run ./tools/loadtest setup -url http://127.0.0.1:17419 -password <one-time> -state lt.json
//	go run ./tools/loadtest run -state lt.json -c 32 -d 20s [-rate 2000] [-readers 4] [-mix js_minified=100]
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loadtest setup|run [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "setup":
		fs := flag.NewFlagSet("setup", flag.ExitOnError)
		u := fs.String("url", "http://127.0.0.1:17419", "server base URL")
		pw := fs.String("password", "", "one-time admin password printed at first start")
		npw := fs.String("new-password", "loadtest-made-up-password-1", "new admin password (made up)")
		repo := fs.String("repo", ".", "repository root (for the fixtures)")
		out := fs.String("state", "loadtest-state.json", "state file to write")
		_ = fs.Parse(os.Args[2:])
		err = setup(*u, *pw, *npw, *repo, *out)
	case "run":
		err = run(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}

type runOpts struct {
	label     string
	conc      int
	dur       time.Duration
	rate      float64
	mix       map[class]float64
	hot       int
	monitors  int
	tail      float64
	gzipMode  string
	readers   int
	readPause time.Duration
	drain     time.Duration
	out       string
	backoff   bool
}

func parseMix(s string) (map[class]float64, error) {
	m := map[class]float64{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		f, err := strconv.ParseFloat(v, 64)
		if !ok || err != nil || f < 0 {
			return nil, fmt.Errorf("bad mix entry %q", part)
		}
		m[class(k)] = f
	}
	return m, nil
}

// result is one worker's tally.
type result struct {
	lat      []time.Duration
	status   map[int]int
	netErrs  int
	sent     map[class]int
	byClass  map[class]map[int]int
	dropped  map[class]int // not sent: the category was rate limited (SDK backoff)
	bytesOut int64
}

func run(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	stPath := fs.String("state", "loadtest-state.json", "state file from setup")
	repo := fs.String("repo", ".", "repository root (for the fixtures)")
	var o runOpts
	fs.StringVar(&o.label, "label", "run", "scenario name for the report")
	fs.IntVar(&o.conc, "c", 32, "concurrent ingest clients")
	fs.DurationVar(&o.dur, "d", 20*time.Second, "duration (at most 60s)")
	fs.Float64Var(&o.rate, "rate", 0, "target envelopes/s over all clients; 0 = as fast as possible")
	mix := fs.String("mix", "py_error=35,node_error=30,js_error=15,js_minified=10,checkin=5,session=5", "traffic mix by class")
	fs.IntVar(&o.hot, "hot", 20, "hot issues per error template")
	fs.IntVar(&o.monitors, "monitors", 500, "distinct cron monitors the check-ins spread over")
	fs.Float64Var(&o.tail, "tail", 0.05, "share of error events that start a new issue")
	fs.StringVar(&o.gzipMode, "gzip", "auto", "auto (as the SDK sent it) | on | off")
	fs.IntVar(&o.readers, "readers", 0, "concurrent UI-style API readers")
	fs.DurationVar(&o.readPause, "read-pause", 0, "pause between reads of one reader")
	fs.DurationVar(&o.drain, "drain", 60*time.Second, "how long to wait for the queue to drain after the run")
	fs.BoolVar(&o.backoff, "sdk-backoff", true, "honour 429 like an SDK: drop events of a limited category until Retry-After / X-Sentry-Rate-Limits ends")
	fs.StringVar(&o.out, "out", "", "append a JSON summary line to this file")
	_ = fs.Parse(args)
	if o.dur > 60*time.Second {
		return fmt.Errorf("-d is capped at 60s")
	}
	var err error
	if o.mix, err = parseMix(*mix); err != nil {
		return err
	}
	st, err := readState(*stPath)
	if err != nil {
		return err
	}
	all, err := loadTemplates(fixturesRoot(*repo), st.Projects)
	if err != nil {
		return err
	}
	byClass := map[class][]*tmpl{}
	for _, t := range all {
		byClass[t.cls] = append(byClass[t.cls], t)
	}
	var classes []class
	var cum []float64
	total := 0.0
	for c, w := range o.mix {
		if w == 0 {
			continue
		}
		if len(byClass[c]) == 0 {
			return fmt.Errorf("no templates for class %s", c)
		}
		total += w
		classes = append(classes, c)
		cum = append(cum, total)
	}
	if total == 0 {
		return fmt.Errorf("empty mix")
	}

	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConns:        o.conc + o.readers + 8,
		MaxIdleConnsPerHost: o.conc + o.readers + 8,
		DisableCompression:  true,
		IdleConnTimeout:     90 * time.Second,
	}
	client := &http.Client{Transport: tr, Timeout: 60 * time.Second}
	mclient := &http.Client{Timeout: 10 * time.Second}

	before, err := scrape(mclient, st.URL)
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	smp := startSampler(mclient, st.URL, 200*time.Millisecond)

	var tailSeq atomic.Uint64
	stopAt := time.Now().Add(o.dur)
	start := time.Now()
	results := make([]*result, o.conc)
	var wg sync.WaitGroup
	for w := 0; w < o.conc; w++ {
		res := &result{status: map[int]int{}, sent: map[class]int{}, byClass: map[class]map[int]int{}, dropped: map[class]int{}}
		results[w] = res
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(w)+1, uint64(time.Now().UnixNano())))
			gen := newGenerator(rng, &tailSeq, o)
			limits := sdkLimits{}
			var interval time.Duration
			if o.rate > 0 {
				interval = time.Duration(float64(time.Second) * float64(o.conc) / o.rate)
			}
			next := start.Add(time.Duration(rng.Int64N(int64(max(interval, time.Millisecond)))))
			for i := 0; ; i++ {
				intended := time.Now()
				if interval > 0 {
					if d := time.Until(next); d > 0 {
						time.Sleep(d)
					}
					intended = next
					next = next.Add(interval)
				}
				if time.Now().After(stopAt) {
					return
				}
				r := rng.Float64() * total
				ci := sort.SearchFloat64s(cum, r)
				if ci >= len(classes) {
					ci = len(classes) - 1
				}
				ts := byClass[classes[ci]]
				t := ts[rng.IntN(len(ts))]
				if o.backoff && limits.limited(t.cls, time.Now()) {
					res.dropped[t.cls]++
					if interval == 0 {
						time.Sleep(2 * time.Millisecond) // closed loop: do not spin while limited
					}
					continue
				}
				req, n := gen.request(st.URL, t)
				resp, err := client.Do(req)
				if err != nil {
					res.netErrs++
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusTooManyRequests {
					limits.note(resp.Header, time.Now())
				}
				res.lat = append(res.lat, time.Since(intended))
				res.status[resp.StatusCode]++
				res.sent[t.cls]++
				if res.byClass[t.cls] == nil {
					res.byClass[t.cls] = map[int]int{}
				}
				res.byClass[t.cls][resp.StatusCode]++
				res.bytesOut += int64(n)
			}
		}(w)
	}
	var rd *readers
	if o.readers > 0 {
		rd = startReaders(st, o.readers, o.readPause, stopAt)
	}
	wg.Wait()
	elapsed := time.Since(start)
	if rd != nil {
		rd.wait()
	}

	// Wait for the writer to drain the queue, then measure what it stored.
	drainStart := time.Now()
	var after map[string]float64
	for {
		after, err = scrape(mclient, st.URL)
		if err == nil && after["telltale_ingest_queue_units"] == 0 {
			time.Sleep(400 * time.Millisecond) // one more flush interval for the last batch
			after, _ = scrape(mclient, st.URL)
			break
		}
		if time.Since(drainStart) > o.drain {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	drained := time.Since(drainStart)
	smp.Stop()
	return report(o, results, elapsed, drained, before, after, smp, rd)
}

// generator fills a template's placeholders and compresses it.
type generator struct {
	rng     *rand.Rand
	tailSeq *atomic.Uint64
	o       runOpts
	buf     []byte
	gzBuf   bytes.Buffer
	gz      *gzip.Writer
}

func newGenerator(rng *rand.Rand, tail *atomic.Uint64, o runOpts) *generator {
	g := &generator{rng: rng, tailSeq: tail, o: o}
	g.gz, _ = gzip.NewWriterLevel(&g.gzBuf, gzip.DefaultCompression)
	return g
}

const hexdigits = "0123456789abcdef"
const base36 = "0123456789abcdefghijklmnopqrstuvwxyz"

func (g *generator) fillHex(b []byte) {
	for i := 0; i < len(b); i += 16 {
		v := g.rng.Uint64()
		for j := 0; j < 16 && i+j < len(b); j++ {
			b[i+j] = hexdigits[v&15]
			v >>= 4
		}
	}
}

func (g *generator) request(base string, t *tmpl) (*http.Request, int) {
	g.buf = append(g.buf[:0], t.body...)
	b := g.buf
	if len(t.evid) > 0 {
		id := make([]byte, 32)
		g.fillHex(id)
		for _, off := range t.evid {
			copy(b[off:], id)
		}
	}
	for _, off := range t.sid {
		g.fillHex(b[off : off+32])
	}
	if len(t.ts) > 0 {
		ts := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		for _, off := range t.ts {
			copy(b[off:], ts)
		}
	}
	if len(t.mon) > 0 {
		slug := fmt.Sprintf("m%07d", g.rng.IntN(max(g.o.monitors, 1)))
		for _, off := range t.mon {
			copy(b[off:], slug)
		}
	}
	if len(t.fp) > 0 {
		var fp [8]byte
		if g.rng.Float64() < g.o.tail {
			n := g.tailSeq.Add(1)
			fp[0] = 'T'
			for i := 7; i >= 1; i-- {
				fp[i] = base36[n%36]
				n /= 36
			}
		} else {
			k := g.rng.IntN(max(g.o.hot, 1))
			copy(fp[:], fmt.Sprintf("H%07d", k))
		}
		for _, off := range t.fp {
			copy(b[off:], fp[:])
		}
	}
	compress := t.gzipped
	switch g.o.gzipMode {
	case "on":
		compress = true
	case "off":
		compress = false
	}
	var body []byte
	if compress {
		g.gzBuf.Reset()
		g.gz.Reset(&g.gzBuf)
		_, _ = g.gz.Write(b)
		_ = g.gz.Close()
		body = append([]byte(nil), g.gzBuf.Bytes()...)
	} else {
		body = append([]byte(nil), b...)
	}
	u := base + t.path
	if t.rawQuery != "" {
		u += "?" + t.rawQuery
	}
	req, _ := http.NewRequest(http.MethodPost, u, bytes.NewReader(body))
	for k, vs := range t.header {
		req.Header[k] = vs
	}
	if compress {
		req.Header.Set("Content-Encoding", "gzip")
	}
	return req, len(body)
}

func pct(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted)-1) * p)
	return sorted[i]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func report(o runOpts, results []*result, elapsed, drained time.Duration, before, after map[string]float64,
	smp *sampler, rd *readers) error {
	var lat []time.Duration
	status := map[int]int{}
	sent := map[class]int{}
	dropped := map[class]int{}
	byClass := map[class]map[int]int{}
	netErrs := 0
	var bytesOut int64
	for _, r := range results {
		lat = append(lat, r.lat...)
		for k, v := range r.status {
			status[k] += v
		}
		for k, v := range r.sent {
			sent[k] += v
		}
		for k, v := range r.dropped {
			dropped[k] += v
		}
		for c, m := range r.byClass {
			if byClass[c] == nil {
				byClass[c] = map[int]int{}
			}
			for k, v := range m {
				byClass[c][k] += v
			}
		}
		netErrs += r.netErrs
		bytesOut += r.bytesOut
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	d := func(k string) float64 { return after[k] - before[k] }
	sec := elapsed.Seconds()
	stored := d("telltale_writer_events_stored_total")
	batches := d("telltale_writer_batches_total")
	sum := map[string]any{
		"label": o.label, "clients": o.conc, "duration_s": round(sec, 2), "target_rate": o.rate, "gzip": o.gzipMode,
		"readers": o.readers, "requests": len(lat), "req_per_s": round(float64(len(lat))/sec, 0),
		"status": status, "net_errors": netErrs, "mb_sent": round(float64(bytesOut)/1e6, 1),
		"p50_ms": ms(pct(lat, 0.50)), "p95_ms": ms(pct(lat, 0.95)), "p99_ms": ms(pct(lat, 0.99)),
		"max_ms":        ms(pct(lat, 1)),
		"events_stored": stored, "stored_per_s_incl_drain": round(stored/(sec+drained.Seconds()), 0),
		"drain_s": round(drained.Seconds(), 2), "writer_batches": batches,
		"events_per_batch": round(stored/max(batches, 1), 1),
		"duplicates":       d("telltale_writer_events_duplicate_total"), "failed": d("telltale_writer_events_failed_total"),
		"discarded":       d("telltale_writer_events_discarded_total"),
		"other_units":     d("telltale_writer_other_units_total"),
		"max_queue_units": smp.maxQueue, "max_queue_fill": round(smp.maxFill, 3),
		"max_heap_mib": round(smp.maxHeap/(1<<20), 0), "db_size_mib": round(after["telltale_db_size_bytes"]/(1<<20), 1),
		"sent_by_class": sent, "status_by_class": byClass, "client_dropped": dropped, "sdk_backoff": o.backoff,
	}
	if rd != nil {
		sum["reads"] = rd.summary()
	}
	fmt.Printf("== %s: %d clients, %.1fs, rate %v, gzip %s, readers %d\n", o.label, o.conc, sec, o.rate, o.gzipMode, o.readers)
	fmt.Printf("   requests %d (%.0f/s)  status %v  net errors %d  %.1f MB sent\n", len(lat), float64(len(lat))/sec, status, netErrs, float64(bytesOut)/1e6)
	fmt.Printf("   by class %v\n   dropped by SDK backoff %v\n", byClass, dropped)
	fmt.Printf("   latency p50 %.2f ms  p95 %.2f ms  p99 %.2f ms  max %.2f ms\n", ms(pct(lat, .5)), ms(pct(lat, .95)), ms(pct(lat, .99)), ms(pct(lat, 1)))
	fmt.Printf("   stored %.0f events (%.0f/s incl. %.2fs drain), %.0f batches (%.1f events/batch), other units %.0f, dup %.0f, failed %.0f\n",
		stored, stored/(sec+drained.Seconds()), drained.Seconds(), batches, stored/max(batches, 1), d("telltale_writer_other_units_total"),
		d("telltale_writer_events_duplicate_total"), d("telltale_writer_events_failed_total"))
	fmt.Printf("   queue peak %.0f units (fill %.2f), heap peak %.0f MiB, db %.1f MiB\n", smp.maxQueue, smp.maxFill, smp.maxHeap/(1<<20), after["telltale_db_size_bytes"]/(1<<20))
	if rd != nil {
		rd.print()
	}
	if o.out != "" {
		f, err := os.OpenFile(o.out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		b, _ := json.Marshal(sum)
		_, err = f.Write(append(b, '\n'))
		return err
	}
	return nil
}

func round(f float64, n int) float64 {
	p := 1.0
	for i := 0; i < n; i++ {
		p *= 10
	}
	return float64(int64(f*p+0.5)) / p
}

// sdkLimits is one client's view of active rate limits, as an SDK transport keeps it.
type sdkLimits map[string]time.Time // category ("" = all) -> until

func category(c class) string {
	switch c {
	case clsCheckIn:
		return "monitor"
	case clsSession:
		return "session"
	}
	return "error"
}

func (l sdkLimits) limited(c class, now time.Time) bool {
	return now.Before(l[""]) || now.Before(l[category(c)])
}

// note reads X-Sentry-Rate-Limits ("<seconds>:<cat;cat>:<scope>[:reason], ...", empty categories = all) or,
// without it, Retry-After for every category.
func (l sdkLimits) note(h http.Header, now time.Time) {
	if v := h.Get("X-Sentry-Rate-Limits"); v != "" {
		for _, part := range strings.Split(v, ",") {
			f := strings.Split(strings.TrimSpace(part), ":")
			secs, err := strconv.Atoi(f[0])
			if err != nil {
				continue
			}
			until := now.Add(time.Duration(secs) * time.Second)
			cats := ""
			if len(f) > 1 {
				cats = f[1]
			}
			if cats == "" {
				l[""] = until
				continue
			}
			for _, c := range strings.Split(cats, ";") {
				l[c] = until
			}
		}
		return
	}
	secs, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil {
		secs = 60
	}
	l[""] = now.Add(time.Duration(secs) * time.Second)
}
