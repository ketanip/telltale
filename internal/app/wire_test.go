package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
)

const fixtureDir = "../../test/conformance/fixtures/python/exception"

func testConfig(t *testing.T, extra string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte("url: http://telltale.test:7419\ndata_dir: " + filepath.Join(t.TempDir(), "data") + "\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func migrated(t *testing.T, cfg *config.Config) {
	t.Helper()
	d, err := OpenDB(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestNewRefusesPendingMigrations(t *testing.T) {
	cfg := testConfig(t, "")
	if _, err := New(context.Background(), cfg, "test", quiet()); err == nil || !strings.Contains(err.Error(), "pending migration") {
		t.Fatalf("err = %v", err)
	}
}

// TestFixtureBecomesIssue runs the whole wired pipeline in process: a captured Python SDK envelope is
// POSTed to the real handler and must come out as an issue row once the batch writer flushes.
func TestFixtureBecomesIssue(t *testing.T) {
	cfg := testConfig(t, "ingest:\n  flush_interval: 20ms\n")
	migrated(t, cfg)
	ctx := context.Background()
	a, err := New(ctx, cfg, "test", quiet())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.HTTP.Handler)
	shut := false
	t.Cleanup(func() {
		srv.Close()
		if !shut {
			_ = a.Shutdown(ctx)
		}
	})

	p, k, err := a.Projects.CreateProject(ctx, CLIActor, "web-shop", "Web shop", "python")
	if err != nil {
		t.Fatal(err)
	}

	var fr struct {
		Headers map[string][]string `json:"headers"`
	}
	raw, err := os.ReadFile(filepath.Join(fixtureDir, "request.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fr); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(fixtureDir, "body.bin"))
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+itoa(p.ID)+"/envelope/", bytes.NewReader(body))
	keyRe := regexp.MustCompile(`sentry_key=[0-9a-f]{32}`)
	for name, vs := range fr.Headers {
		switch name {
		case "Host", "Content-Length":
			continue
		}
		for _, v := range vs {
			req.Header.Add(name, keyRe.ReplaceAllString(v, "sentry_key="+k.PublicKey))
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(rb), `"id"`) {
		t.Fatalf("ingest answered %d %s", resp.StatusCode, rb)
	}

	var title string
	var shortID int64
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = a.DB.Read().QueryRowContext(ctx, `SELECT short_id, title FROM issues WHERE project_id = ?`, p.ID).Scan(&shortID, &title)
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("no issue row after flush: %v (writer stats %+v)", err, a.Writer.Stats())
	}
	if shortID != 1 || !strings.Contains(title, "ValueError") {
		t.Fatalf("issue short_id %d title %q", shortID, title)
	}

	for path, want := range map[string]string{
		"/readyz":  `"writer":"ok"`,
		"/healthz": `"db":"ok"`,
		"/metrics": "telltale_writer_events_stored_total 1\n",
	} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s", path, r.StatusCode, b)
		}
	}

	srv.Close()
	shut = true
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Shutdown(sctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestCreateProjectPrintsDSN(t *testing.T) {
	cfg := testConfig(t, "")
	migrated(t, cfg)
	p, err := CreateProject(context.Background(), cfg, "web-shop", "", "javascript")
	if err != nil {
		t.Fatal(err)
	}
	want := "http://" + p.Key.PublicKey + "@telltale.test:7419/" + itoa(p.Project.ID)
	if p.DSN != want || p.Project.Name != "web-shop" || p.Project.Platform != "javascript" {
		t.Fatalf("dsn %q (want %q), project %+v", p.DSN, want, p.Project)
	}
	if !strings.Contains(string(p.Project.InboundFilters), `"browser_extensions":true`) {
		t.Fatalf("default filters not applied: %s", p.Project.InboundFilters)
	}
	if _, err := CreateProject(context.Background(), cfg, "web-shop", "", ""); err == nil {
		t.Fatal("duplicate slug accepted")
	}
}

func TestIngestOptionsFromConfig(t *testing.T) {
	cfg := testConfig(t, "ingest:\n  max_body_size: 5MiB\n  max_items: 50\n  backpressure_retry_after: 9s\n  default_daily_cap: 1000\n")
	o := IngestOptions(cfg)
	d := ingest.DefaultOptions()
	if o.MaxBodySize != 5<<20 || o.MaxItems != 50 || o.BackpressureRetryAfter != 9*time.Second || o.DefaultDailyCap != 1000 ||
		o.MaxEnvelopeSize != d.MaxEnvelopeSize || o.MaxClientReportSize != d.MaxClientReportSize || o.BodyReadTimeout != d.BodyReadTimeout {
		t.Fatalf("options %+v", o)
	}
}

func TestTrustedProxies(t *testing.T) {
	got, err := trustedProxies([]string{"10.0.0.0/8", "192.168.1.7", "::1"})
	if err != nil || len(got) != 3 || got[1].String() != "192.168.1.7/32" || got[2].String() != "::1/128" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := trustedProxies([]string{"nope", "10.0.0.0/99"}); err == nil || strings.Count(err.Error(), "trusted_proxies") != 2 {
		t.Fatalf("err = %v", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type recOutcomes struct{ got []ingest.OutcomeBatch }

func (r *recOutcomes) RecordOutcomes(_ context.Context, b ingest.OutcomeBatch) {
	r.got = append(r.got, b)
}

func TestHashDiscarderUsesProjectFilters(t *testing.T) {
	cfg := testConfig(t, "")
	migrated(t, cfg)
	ctx := context.Background()
	a, err := New(ctx, cfg, "test", quiet())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Shutdown(ctx) })
	p, _, err := a.Projects.CreateProject(ctx, CLIActor, "api", "API", "python")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ev, err := errortracker.Prepare(&ingest.EventItem{
		UnitMeta: ingest.UnitMeta{ProjectID: p.ID, KeyID: 1, Received: now},
		Record: ingest.EventRecord{EventID: strings.Repeat("ab", 16), Timestamp: now, Received: now, Level: "error",
			Platform: "python", Exception: &ingest.ExceptionInfo{Type: "KeyError", Value: "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recOutcomes{}
	h := hashDiscarder{keys: a.Keys, outcomes: rec, log: quiet()}
	if h.DiscardEvent(ctx, ev) {
		t.Fatal("discarded before the hash was listed")
	}
	list := `{"discarded_hashes":["` + hex.EncodeToString(ev.Group.Hash[:]) + `"]}`
	if err := a.Projects.SetInboundFilters(ctx, CLIActor, p.ID, json.RawMessage(list)); err != nil {
		t.Fatal(err)
	}
	if !h.DiscardEvent(ctx, ev) {
		t.Fatal("listed hash not discarded")
	}
	if len(rec.got) != 1 || rec.got[0].Outcomes[0].Kind != ingest.OutcomeFiltered || rec.got[0].Outcomes[0].Reason != "discarded_hash" {
		t.Fatalf("outcomes %+v", rec.got)
	}
}

func TestNewWiresServicesAndBootstrapsAdmin(t *testing.T) {
	cfg := testConfig(t, "")
	migrated(t, cfg)
	ctx := context.Background()
	a, err := New(ctx, cfg, "test", quiet())
	if err != nil {
		t.Fatal(err)
	}
	if a.Identity == nil || a.Tokens == nil || a.Workflow == nil || a.Search == nil || a.Retention == nil ||
		a.Eraser == nil || a.Activity == nil || a.Issues == nil || a.API == nil {
		t.Fatalf("service not wired: %+v", a)
	}
	u, err := a.Identity.GetUserByUsername(ctx, identity.BootstrapUsername)
	if err != nil || !u.MustChangePassword {
		t.Fatalf("admin not bootstrapped: %+v %v", u, err)
	}
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// A second start does not create another admin.
	b, err := New(ctx, cfg, "test", quiet())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Shutdown(ctx)
	if n, _ := b.Identity.CountUsers(ctx); n != 1 {
		t.Fatalf("users = %d after restart", n)
	}
}
