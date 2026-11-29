package main

import (
	"bufio"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// scrape reads the server's /metrics (Prometheus text format, no labels needed here).
func scrape(c *http.Client, base string) (map[string]float64, error) {
	resp, err := c.Get(base + "/metrics")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out := map[string]float64{}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		name, val, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			out[name] = f
		}
	}
	return out, sc.Err()
}

// sampler polls /metrics and keeps the peaks of the gauges that matter under load.
type sampler struct {
	mu        sync.Mutex
	maxQueue  float64
	maxFill   float64
	maxHeap   float64
	maxGorout float64
	stop      chan struct{}
	done      chan struct{}
}

func startSampler(c *http.Client, base string, every time.Duration) *sampler {
	s := &sampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				m, err := scrape(c, base)
				if err != nil {
					continue
				}
				s.mu.Lock()
				s.maxQueue = max(s.maxQueue, m["telltale_ingest_queue_units"])
				s.maxFill = max(s.maxFill, m["telltale_ingest_queue_fill_ratio"])
				s.maxHeap = max(s.maxHeap, m["telltale_go_heap_alloc_bytes"])
				s.maxGorout = max(s.maxGorout, m["telltale_go_goroutines"])
				s.mu.Unlock()
			}
		}
	}()
	return s
}

func (s *sampler) Stop() { close(s.stop); <-s.done }
