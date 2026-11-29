package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startApp wires a full App on a migrated temp database and serves it in process.
func startApp(t *testing.T, extra string) (*App, *httptest.Server) {
	t.Helper()
	cfg := testConfig(t, extra)
	migrated(t, cfg)
	ctx := context.Background()
	a, err := New(ctx, cfg, "test", quiet())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.HTTP.Handler)
	t.Cleanup(func() {
		srv.Close()
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = a.Shutdown(sctx)
	})
	return a, srv
}

func TestConformanceRoutesAbsentWhenDisabled(t *testing.T) {
	_, srv := startApp(t, "")
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/__conformance/setup"},
		{http.MethodGet, "/__conformance/observations/1"},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(`{"project_id":1}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 (conformance is off)", c.method, c.path, resp.StatusCode)
		}
	}
}

// TestConformanceRoundTrip: setup creates project 1 with the fixture's key, a tagged envelope is ingested,
// and its observation carries the outcomes and the extracted event record.
func TestConformanceRoundTrip(t *testing.T) {
	a, srv := startApp(t, "server: {listen: \"127.0.0.1:0\"}\ningest: {flush_interval: 20ms}\nconformance: {enabled: true}\n")
	const key = "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	post := func(path, body string) (int, string) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if st, b := post("/__conformance/setup", `{"project_id": 1, "public_keys": ["`+key+`"], "key": "active",
		"allowed_origins": ["*"], "ip": "keep"}`); st != http.StatusOK {
		t.Fatalf("setup = %d %s", st, b)
	}
	if st, _ := post("/__conformance/setup", `{"project_id": 1, "ip": "sideways"}`); st != http.StatusBadRequest {
		t.Fatalf("bad ip: status %d", st)
	}

	body, err := os.ReadFile(filepath.Join(fixtureDir, "body.bin"))
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/1/envelope/", bytes.NewReader(body))
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/x-sentry-envelope")
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_key="+key+", sentry_version=7")
	req.Header.Set("X-Telltale-Conformance-Seq", "7")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ingest = %d %s", resp.StatusCode, rb)
	}

	r, err := http.Get(srv.URL + "/__conformance/observations/7")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var obs struct {
		OutcomesRecorded bool `json:"outcomes_recorded"`
		Outcomes         []struct {
			ItemIndex int    `json:"item_index"`
			ItemType  string `json:"item_type"`
			Kind      string `json:"kind"`
		} `json:"outcomes"`
		Records map[string][]map[string]any `json:"records"`
	}
	if err := json.NewDecoder(r.Body).Decode(&obs); err != nil || r.StatusCode != http.StatusOK {
		t.Fatalf("observations = %d, %v", r.StatusCode, err)
	}
	if !obs.OutcomesRecorded || len(obs.Outcomes) != 1 || obs.Outcomes[0].ItemType != "event" || obs.Outcomes[0].Kind != "kept" {
		t.Fatalf("outcomes = %+v", obs)
	}
	ev := obs.Records["events"]
	if len(ev) != 1 || ev[0]["exception.type"] != "ValueError" {
		t.Fatalf("records = %+v", obs.Records)
	}
	if _, err := time.Parse(time.RFC3339Nano, ev[0]["received"].(string)); err != nil {
		t.Fatalf("received is not RFC 3339: %v", ev[0]["received"])
	}
	// The writer has finished with it: the event row exists.
	var n int
	if err := a.DB.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM events WHERE project_id = 1`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events rows = %d, %v", n, err)
	}

	if r2, _ := http.Get(srv.URL + "/__conformance/observations/8"); r2.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown seq = %d", r2.StatusCode)
	}
}
