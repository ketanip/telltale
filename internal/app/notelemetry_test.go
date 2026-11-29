package app

// No-telemetry test (D26: "the binary never phones home"). Three checks, because no single one is enough:
//
//  1. Runtime guard: the process-wide defaults that code uses when nobody configured anything,
//     http.DefaultTransport and net.DefaultResolver, are replaced by ones that record every use. The app is
//     started, a project is created, an event is ingested and stored, the health endpoints are read and the
//     app is shut down. Any use of the guards fails the test.
//  2. Source guard: every non-test .go file in internal/ and cmd/ that can open an outbound connection
//     (an HTTP client, a dialer, a resolver call, ACME) must be on the allowlist below, each entry with the
//     configured target it talks to. A new file that dials out fails the test until a person reviews it and
//     adds it here, and docs/compliance/README.md is updated.
//  3. Dependency guard: go.mod must not require a known telemetry or error-reporting SDK.
//
// Limits (also in docs/compliance/README.md): the runtime guard sees only code that uses the Go defaults. Code
// that builds its own net.Dialer or http.Client (the notification, uptime and agent-trigger adapters, ACME and
// the S3 backup client do) is not seen by it; check 2 covers those by listing them. The run is short, so jobs
// that fire only on a long timer (the weekly digest, the 6-hourly retention job) are covered by check 2, not by
// check 1. Nothing here watches the network from outside: for that, run Telltale in a container or VM with no
// outbound route and see that it works (docs/compliance/README.md).

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// outboundGuard records every attempt to use a guarded default.
type outboundGuard struct {
	mu   sync.Mutex
	hits []string
}

func (g *outboundGuard) hit(what string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hits = append(g.hits, what)
}

func (g *outboundGuard) list() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.hits...)
}

type guardTransport struct{ g *outboundGuard }

func (t guardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.g.hit("http.DefaultTransport: " + r.Method + " " + r.URL.Host)
	return nil, fmt.Errorf("no-telemetry guard: outbound request to %s", r.URL.Host)
}

// installGuards replaces the Go defaults for the duration of the test.
func installGuards(t *testing.T) *outboundGuard {
	t.Helper()
	g := &outboundGuard{}
	oldT, oldR := http.DefaultTransport, net.DefaultResolver
	http.DefaultTransport = guardTransport{g}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(_ context.Context, network, address string) (net.Conn, error) {
			g.hit("net.DefaultResolver: " + network + " " + address)
			return nil, fmt.Errorf("no-telemetry guard: DNS lookup via %s", address)
		},
	}
	t.Cleanup(func() { http.DefaultTransport, net.DefaultResolver = oldT, oldR })
	return g
}

func TestNoTelemetryRuntime(t *testing.T) {
	g := installGuards(t)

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

	// The client that talks to the test server is its own, so it does not touch the guarded default.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	eventID := strings.Repeat("ab", 16)
	event := `{"event_id":"` + eventID + `","timestamp":"` + now + `","platform":"python","level":"error",` +
		`"exception":{"values":[{"type":"ValueError","value":"made-up failure"}]}}`
	envelope := `{"event_id":"` + eventID + `"}` + "\n" + `{"type":"event","length":` + itoa(int64(len(event))) + `}` + "\n" + event + "\n"
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+itoa(p.ID)+"/envelope/", bytes.NewReader([]byte(envelope)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+k.PublicKey)
	req.Header.Set("Content-Type", "application/x-sentry-envelope")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ingest answered %d %s", resp.StatusCode, body)
	}

	var n int
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = a.DB.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM issues WHERE project_id = ?`, p.ID).Scan(&n)
		if (err == nil && n == 1) || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || n != 1 {
		t.Fatalf("event not stored: issues=%d err=%v", n, err)
	}

	for _, path := range []string{"/healthz", "/readyz", "/metrics", "/"} {
		r, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}

	// Let the background workers (workflow, retention, tokens, notifications, alerts, monitors, agent work)
	// run their first pass.
	time.Sleep(300 * time.Millisecond)

	srv.Close()
	shut = true
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Shutdown(sctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	if hits := g.list(); len(hits) > 0 {
		t.Fatalf("the app used the Go network defaults, which means an outbound call nobody configured:\n  %s",
			strings.Join(hits, "\n  "))
	}
}

// outboundAllowlist maps a file (relative to the repository root) to the configured target it may call.
// Nothing else in internal/ or cmd/ may open an outbound connection.
var outboundAllowlist = map[string]string{
	"internal/modules/monitors/uptime.go":                 "uptime monitors: URLs a person added in the UI",
	"internal/modules/notifications/httpclient.go":        "Slack, webhook and Telegram channels: URLs a person added; notifications.telegram_api_url",
	"internal/modules/notifications/adapter_email.go":     "e-mail channels: notifications.smtp.host",
	"internal/modules/errortracker/agentwork/triggers.go": "agent triggers: the endpoint a person configured",
	"internal/modules/errortracker/agentwork/dispatch.go": "agent triggers: the endpoint a person configured",
	"internal/platform/tlsx/tlsx.go":                      "server.tls.mode auto: server.tls.acme_directory (Let's Encrypt by default)",
	"internal/modules/ops/selfmon/report.go":              "self_monitoring.report_to_dsn: off unless the operator sets a DSN (empty by default)",
	"internal/modules/ops/backup/options.go":              "backup.replica s3: backup.s3.bucket / backup.s3.endpoint (the S3 client lives in the Litestream library)",
	"internal/api/mcp_dispatch.go":                        "in-process: builds a request for the same server's handler, no network",
	"internal/platform/config/notifications.go":           "validation of URLs and addresses only, no connection",
	"internal/modules/notifications/digest.go":            "matches the pattern but only formats; no connection",
	"cmd/telltale/doctor.go":                              "doctor reads certificates and checks ports on this host",
	"cmd/telltale/owner_unix.go":                          "user.LookupId reads the local user database, not the network",
}

var outboundPattern = regexp.MustCompile(`http\.NewRequest|http\.Client\{|http\.DefaultClient|http\.DefaultTransport|` +
	`http\.Get\(|http\.Post\(|http\.PostForm\(|http\.Head\(|net\.Dialer|\.DialContext\(|net\.Dial\(|net\.DialTimeout\(|tls\.Dial|` +
	`net\.LookupHost|net\.LookupIP|net\.LookupAddr|net\.DefaultResolver|net\.Resolver|autocert\.|smtp\.Dial|smtp\.SendMail|` +
	`s3\.New|s3\.NewFromConfig|NewReplicaClient`)

func TestNoTelemetrySourceGuard(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string][]string{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			// This file's own test helpers are _test files, so they are skipped above.
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(raw), "\n") {
				code, _, _ := strings.Cut(line, "//")
				if outboundPattern.MatchString(code) {
					rel, _ := filepath.Rel(root, path)
					rel = filepath.ToSlash(rel)
					found[rel] = append(found[rel], fmt.Sprintf("line %d: %s", i+1, strings.TrimSpace(code)))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var unknown []string
	for file, lines := range found {
		if _, ok := outboundAllowlist[file]; !ok {
			unknown = append(unknown, file+"\n    "+strings.Join(lines, "\n    "))
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		t.Fatalf("code that can open an outbound connection outside the reviewed list (D26: no telemetry). "+
			"If the target is configured by the operator, add the file to outboundAllowlist and to docs/compliance/README.md:\n  %s",
			strings.Join(unknown, "\n  "))
	}
	// A stale allowlist entry hides nothing, but keeps the list honest.
	for file := range outboundAllowlist {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil {
			t.Errorf("outboundAllowlist names %s, which does not exist: remove or rename the entry", file)
		}
	}
}

func TestNoTelemetryDependencyGuard(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{
		"github.com/getsentry/", "go.opentelemetry.io/otel/exporters", "github.com/posthog/", "github.com/segmentio/analytics-go",
		"github.com/DataDog/", "github.com/newrelic/", "github.com/bugsnag/", "github.com/rollbar/", "github.com/honeycombio/",
		"github.com/mixpanel/", "github.com/amplitude/", "github.com/grafana/pyroscope-go", "github.com/google/go-github",
	}
	for _, line := range strings.Split(string(raw), "\n") {
		for _, f := range forbidden {
			if strings.Contains(strings.ToLower(line), strings.ToLower(f)) {
				t.Errorf("go.mod requires a telemetry or reporting SDK (%s): %s", f, strings.TrimSpace(line))
			}
		}
	}
}
