package conformance

// Live mode (opt-in): build and start a real telltale, run the real SDK scripts against it and check the
// same expect.yml files. Owner rule: end-to-end runs only when the backend is done, so this test skips
// unless TELLTALE_CONFORMANCE_LIVE=1. (An environment variable is acceptable here: this is a test tool,
// not the telltale binary, which reads configuration only from telltale.yml.)
//
// How it works:
//
//  1. go build ./cmd/telltale; write a conformance telltale.yml (liveConfig); telltale migrate; telltale serve.
//  2. Start a recording proxy on another port. The SDK scripts get the proxy's port, so their DSN points at
//     it. The proxy answers the scripts' POST /__scenario itself and forwards every other request to
//     telltale with an X-Telltale-Conformance-Seq header, recording request and response.
//  3. Per fixture: POST /__conformance/setup on telltale (project, keys, setup), run the scenario script,
//     then read each request's outcomes and records from GET /__conformance/observations/<seq>.
//  4. Check them with the fixture-mode checks. $header_event_id refers to the live request's envelope.
//
// The two /__conformance endpoints and the `conformance:` config key are a contract telltale has to provide
// (README "Live mode"); until it does, live mode fails at startup or setup with a clear message.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ketanip/telltale/test/conformance/runner"
)

const (
	liveEnv       = "TELLTALE_CONFORMANCE_LIVE"
	liveSeqHeader = "X-Telltale-Conformance-Seq"
	liveClientIP  = "127.0.0.1" // telltale sees the proxy on loopback; no trusted proxies are configured
	scriptTimeout = 3 * time.Minute
)

// liveConfig is the conformance telltale.yml (EXPECT_FORMAT.md 2.1). The `conformance:` block turns on
// the test-only endpoints; it must never be set in production.
const liveConfig = `url: http://127.0.0.1:%[1]d
data_dir: %[2]s
server:
  listen: "127.0.0.1:%[1]d"
  tls:
    mode: "off"
conformance:
  enabled: true
`

func TestLive(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skipf("live mode is opt-in: set %s=1 (builds telltale and runs the real SDK scripts)", liveEnv)
	}
	fixtures, errs := runner.LoadFixtures(fixturesDir(t))
	if len(errs) > 0 {
		t.Fatalf("expect.yml validation failed:\n  %s", strings.Join(errs, "\n  "))
	}
	for _, tool := range []string{"go", "uv", "node", "pnpm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("live mode needs %s on PATH: %v", tool, err)
		}
	}
	confDir := filepath.Dir(fixturesDir(t))
	repoRoot := filepath.Join(confDir, "..", "..")
	tmp := t.TempDir()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	base := startTelltale(ctx, t, repoRoot, tmp)
	prepareScripts(ctx, t, confDir)

	proxy := newLiveProxy(base)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyPort := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	for _, fx := range fixtures {
		t.Run(fx.Scenario(), func(t *testing.T) {
			if fx.Expect.Pending != "" {
				t.Skip("pending: " + fx.Expect.Pending)
			}
			if err := liveSetup(base, fx); err != nil {
				t.Fatalf("POST /__conformance/setup: %v", err)
			}
			proxy.reset()
			if err := runScenario(ctx, confDir, fx, proxyPort); err != nil {
				t.Fatalf("scenario script: %v", err)
			}
			exchanges := proxy.wait(len(fx.Requests), 5*time.Second)
			// Observations first: pairing a live request with a captured one may need to look at them.
			obsBySeq := map[int]*runner.Observation{}
			for _, ex := range exchanges {
				obs, err := fetchObservation(base, ex.seq)
				if err != nil {
					t.Errorf("%s seq %d (%s): observations: %v", fx.Scenario(), ex.seq, requestShape(ex.req), err)
					continue
				}
				obs.Response = ex.resp
				obsBySeq[ex.seq] = obs
			}
			check := func(i int, ex *liveExchange) []string {
				obs := obsBySeq[ex.seq]
				if obs == nil {
					return []string{"no observation"}
				}
				req := *ex.req
				req.Name = fx.Requests[i].Name
				return runner.CheckRequest(fx, &req, &fx.Expect.Requests[i], obs, liveClientIP)
			}
			pairs, problems := pairExchanges(fx.Requests, exchanges,
				func(i int, ex *liveExchange) bool { return len(check(i, ex)) == 0 })
			for _, p := range problems {
				t.Errorf("%s: %s (re-capture and review expect.yml)", fx.Scenario(), p)
			}
			for _, pr := range pairs {
				if obsBySeq[pr.ex.seq] == nil {
					continue // reported above
				}
				for _, line := range check(pr.fixture, pr.ex) {
					t.Error(line)
				}
			}
		})
	}
}

// requestShape is what pairs a live request with a captured one: the method and the envelope item types.
func requestShape(rf *runner.RequestFile) string {
	shape := rf.Method
	if rf.Envelope != nil {
		shape += " " + strings.Join(rf.Envelope.ItemTypes, ",")
	}
	return shape
}

type livePair struct {
	fixture int // index into fx.Requests / fx.Expect.Requests
	ex      *liveExchange
}

// pairExchanges pairs each live request (arrival order) with the first unused captured request of the same
// shape. SDKs do not fix the order of concurrent sends (a browser may send the message before the session),
// and a browser that cached a preflight (Access-Control-Max-Age) sends fewer OPTIONS than at capture; both
// are tolerated. Anything else (a live request with no captured counterpart, a captured non-preflight
// request that never arrived, no preflight at all where the capture had some) is reported.
//
// Among several unused captured requests of the same shape (two check-ins sent concurrently), the first one
// that fits (all its checks pass) is taken, else the first one, so a real difference is still reported.
func pairExchanges(reqs []*runner.RequestFile, exchanges []*liveExchange, fits func(int, *liveExchange) bool) ([]livePair, []string) {
	used := make([]bool, len(reqs))
	var pairs []livePair
	var problems []string
	for _, ex := range exchanges {
		shape, found := requestShape(ex.req), -1
		for i, rf := range reqs {
			if used[i] || requestShape(rf) != shape {
				continue
			}
			if found < 0 {
				found = i
			}
			if fits(i, ex) {
				found = i
				break
			}
		}
		if found < 0 {
			problems = append(problems, fmt.Sprintf("the SDK sent a request (%s) the fixture does not have", shape))
			continue
		}
		used[found] = true
		pairs = append(pairs, livePair{found, ex})
	}
	missingPreflights, sawPreflight := 0, false
	for i, rf := range reqs {
		switch {
		case used[i]:
			sawPreflight = sawPreflight || rf.Method == http.MethodOptions
		case rf.Method == http.MethodOptions:
			missingPreflights++
		default:
			problems = append(problems, fmt.Sprintf("the SDK never sent %s (%s)", rf.Name, requestShape(rf)))
		}
	}
	if missingPreflights > 0 && !sawPreflight {
		problems = append(problems, fmt.Sprintf("the browser sent none of the %d preflights", missingPreflights))
	}
	sort.Slice(pairs, func(a, b int) bool { return pairs[a].fixture < pairs[b].fixture })
	return pairs, problems
}

// startTelltale builds the binary, writes the config, migrates and serves; it returns the base URL.
func startTelltale(ctx context.Context, t *testing.T, repoRoot, tmp string) string {
	t.Helper()
	bin := filepath.Join(tmp, "telltale")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/telltale")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/telltale: %v\n%s", err, out)
	}
	port := freePort(t)
	cfg := filepath.Join(tmp, "telltale.yml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(liveConfig, port, filepath.Join(tmp, "data"))), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, bin, "migrate", "--config", cfg).CombinedOutput(); err != nil {
		t.Fatalf("telltale migrate: %v\n%s", err, out)
	}
	logf, err := os.Create(filepath.Join(tmp, "serve.log"))
	if err != nil {
		t.Fatal(err)
	}
	serve := exec.CommandContext(ctx, bin, "serve", "--config", cfg)
	serve.Stdout, serve.Stderr = logf, logf
	if err := serve.Start(); err != nil {
		t.Fatalf("telltale serve: %v", err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Kill()
		_ = serve.Wait()
		_ = logf.Close()
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return base
			}
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(tmp, "serve.log"))
			t.Fatalf("telltale did not become healthy on %s:\n%s", base, log)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// prepareScripts installs the pinned SDKs and builds the browser bundle once.
func prepareScripts(ctx context.Context, t *testing.T, confDir string) {
	t.Helper()
	steps := []struct {
		dir  string
		args []string
	}{
		{"python", []string{"uv", "sync", "--quiet"}},
		{"js", []string{"pnpm", "install", "--frozen-lockfile", "--silent"}},
		{"js", []string{"node", "build-browser.mjs"}},
	}
	for _, s := range steps {
		cmd := exec.CommandContext(ctx, s.args[0], s.args[1:]...)
		cmd.Dir = filepath.Join(confDir, s.dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s (in %s): %v\n%s", strings.Join(s.args, " "), s.dir, err, out)
		}
	}
}

// runScenario runs one fixture's SDK script against the proxy, the same way capture.sh does.
func runScenario(ctx context.Context, confDir string, fx *runner.Fixture, port int) error {
	ctx, cancel := context.WithTimeout(ctx, scriptTimeout)
	defer cancel()
	p := strconv.Itoa(port)
	var cmd *exec.Cmd
	switch fx.SDK {
	case "python":
		args := []string{"run", "--quiet"}
		if fx.Name == "compression_br" {
			args = append(args, "--with", "brotli==1.2.0")
		}
		cmd = exec.CommandContext(ctx, "uv", append(args, "python", "run.py", p, fx.Name)...)
		cmd.Dir = filepath.Join(confDir, "python")
	case "node":
		cmd = exec.CommandContext(ctx, "node", "node-scenarios.mjs", p, fx.Name)
		cmd.Dir = filepath.Join(confDir, "js")
	case "browser":
		cmd = exec.CommandContext(ctx, "node", "browser-scenarios.mjs", p, fx.Name)
		cmd.Dir = filepath.Join(confDir, "js")
	default:
		return fmt.Errorf("unknown sdk %q", fx.SDK)
	}
	out, err := cmd.CombinedOutput()
	if err != nil && !(fx.SDK == "node" && fx.Name == "sessions_crashed") { // exits non-zero by design
		return fmt.Errorf("%v\n%s", err, out)
	}
	return nil
}

// liveSetup applies a fixture's server setup (EXPECT_FORMAT.md 2.1 and 3.1) through the test-only endpoint.
func liveSetup(base string, fx *runner.Fixture) error {
	s := fx.Expect.Setup
	origins := s.AllowedOrigins
	if origins == nil {
		origins = []string{"*"}
	}
	var projectID int64
	keySet := map[string]bool{}
	for _, rf := range fx.Requests {
		if id := rf.ProjectID(); id != 0 {
			projectID = id
		}
		if k := rf.PublicKey(); k != "" {
			keySet[strings.ToLower(k)] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	body, _ := json.Marshal(map[string]any{
		"project_id":      projectID,
		"public_keys":     keys,
		"key":             s.Key,
		"allowed_origins": origins,
		"ip":              s.IP,
	})
	resp, err := http.Post(base+"/__conformance/setup", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("status %d: %s", resp.StatusCode, b)
	}
	return nil
}

// liveObservation is the JSON shape of GET /__conformance/observations/<seq>.
type liveObservation struct {
	OutcomesRecorded bool `json:"outcomes_recorded"`
	Outcomes         []struct {
		ItemIndex int    `json:"item_index"`
		ItemType  string `json:"item_type"`
		Kind      string `json:"kind"`
		Reason    string `json:"reason"`
	} `json:"outcomes"`
	Records map[string][]map[string]any `json:"records"`
}

func fetchObservation(base string, seq int) (*runner.Observation, error) {
	resp, err := http.Get(fmt.Sprintf("%s/__conformance/observations/%d", base, seq))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, b)
	}
	var lo liveObservation
	if err := json.NewDecoder(resp.Body).Decode(&lo); err != nil {
		return nil, err
	}
	obs := &runner.Observation{OutcomesRecorded: lo.OutcomesRecorded, Records: lo.Records}
	if obs.Records == nil {
		obs.Records = map[string][]map[string]any{}
	}
	for _, o := range lo.Outcomes {
		obs.Outcomes = append(obs.Outcomes, runner.ObservedOutcome{Index: o.ItemIndex, Type: o.ItemType,
			Kind: o.Kind, Reason: o.Reason})
	}
	return obs, nil
}

// liveProxy forwards SDK traffic to telltale and records every exchange.
type liveProxy struct {
	target string
	client *http.Client
	mu     sync.Mutex
	seq    int
	ex     []*liveExchange
}

type liveExchange struct {
	seq  int
	req  *runner.RequestFile
	resp *runner.Response
}

func newLiveProxy(target string) *liveProxy {
	return &liveProxy{target: target, client: runner.NewFixtureClient()}
}

func (p *liveProxy) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ex = nil
}

// wait returns the recorded exchanges once n arrived or the timeout passed (SDKs flush before exiting,
// so this only covers stragglers).
func (p *liveProxy) wait(n int, timeout time.Duration) []*liveExchange {
	deadline := time.Now().Add(timeout)
	for {
		p.mu.Lock()
		got := len(p.ex)
		p.mu.Unlock()
		if got >= n || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := append([]*liveExchange(nil), p.ex...)
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq }) // arrival order
	return out
}

func (p *liveProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/__scenario" { // scripts announce their scenario; the runner already knows it
		w.WriteHeader(http.StatusOK)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rf := &runner.RequestFile{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		Header: r.Header.Clone(), Body: body}
	if r.ContentLength >= 0 && len(body) > 0 {
		rf.Header.Set("Content-Length", strconv.Itoa(len(body)))
	} else {
		rf.Header.Del("Content-Length")
	}
	if len(body) > 0 {
		rf.Envelope, rf.DecodeErr = runner.DecodeEnvelope(r.Header.Get("Content-Encoding"), body)
	}
	p.mu.Lock()
	p.seq++
	seq := p.seq
	p.mu.Unlock()
	resp, err := runner.Replay(p.client, p.target, rf, http.Header{liveSeqHeader: {strconv.Itoa(seq)}})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	p.mu.Lock()
	p.ex = append(p.ex, &liveExchange{seq: seq, req: rf, resp: resp})
	p.mu.Unlock()
	for k, vs := range resp.Header {
		if k == "Content-Length" || k == "Transfer-Encoding" || k == "Connection" {
			continue
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.Status)
	_, _ = w.Write(resp.Body)
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
