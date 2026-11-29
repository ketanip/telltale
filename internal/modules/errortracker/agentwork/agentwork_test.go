package agentwork_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/agentwork"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

// All data here is made up (rule 10).

var t0 = time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)

var (
	alice = activity.UserActor(1, "alice", activity.ViaUI)
	bob   = activity.UserActor(2, "bob", activity.ViaAPI)
	bot   = activity.AgentActor(9, "claude-fixer", activity.ViaMCP, activity.TrustFull)
	bot2  = activity.AgentActor(10, "other-bot", activity.ViaAPI, activity.TrustFull)
)

type env struct {
	t     *testing.T
	d     *db.DB
	clk   *clock.Fake
	store *sqlitestore.Store
	wf    *workflow.Service
	svc   *agentwork.Service
	n     int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := t0.UnixMilli()
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('web-shop', 'Web shop', ?, ?)`, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(t0)
	lg := slog.New(slog.DiscardHandler)
	store := sqlitestore.New(d, et.StoreConfig{Clock: clk, Logger: lg})
	wf := workflow.New(d, clk, workflow.Deps{Cache: store, Logger: lg})
	return &env{t: t, d: d, clk: clk, store: store, wf: wf,
		svc: agentwork.New(agentwork.Deps{DB: d, Clock: clk, Resolver: wf, Logger: lg})}
}

// ingest stores one made-up event with frames and breadcrumbs and returns its issue id.
func (e *env) ingest(typ string) int64 {
	e.t.Helper()
	e.n++
	id := fmt.Sprintf("%032x", e.n)
	tags := map[string]string{"level": "error", "browser": "=cmd|' /C calc'!A0"}
	frames := []any{
		map[string]any{"filename": "lib/framework.py", "function": "dispatch", "lineno": 10, "in_app": false},
		map[string]any{"filename": "shop/cart.py", "function": "add_item", "lineno": 42, "in_app": true,
			"context_line": "    return items[sku]  # ```"},
	}
	body := map[string]any{"event_id": id, "level": "error", "platform": "python",
		"exception": map[string]any{"values": []any{map[string]any{"type": typ, "value": "'sku-7'",
			"mechanism":  map[string]any{"type": "generic", "handled": false},
			"stacktrace": map[string]any{"frames": frames}}}},
		"breadcrumbs": map[string]any{"values": []any{map[string]any{"timestamp": 1764411300.5, "category": "http",
			"level": "info", "message": "GET /cart"}}},
		"tags": tags, "request": map[string]any{"method": "POST", "url": "https://shop.example.test/cart"}}
	payload, _ := json.Marshal(body)
	item := &ingest.EventItem{
		UnitMeta: ingest.UnitMeta{ProjectID: 1, KeyID: 1, Received: t0},
		Record: ingest.EventRecord{EventID: id, Timestamp: t0, Received: t0, Level: "error", Platform: "python", Handled: false,
			Tags: tags, Exception: &ingest.ExceptionInfo{Type: typ, Value: "'sku-7'"},
			Frame: &ingest.FrameInfo{Filename: "shop/cart.py", Module: "shop.cart", Function: "add_item"}},
		Payload: payload,
	}
	p, err := et.Prepare(item)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.store.WriteEvents(context.Background(), []*et.PreparedEvent{p}); err != nil {
		e.t.Fatal(err)
	}
	return e.int(`SELECT issue_id FROM events WHERE event_id = ?`, p.EventID[:])
}

func (e *env) int(q string, args ...any) int64 {
	e.t.Helper()
	var v int64
	if err := e.d.Read().QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return v
}

func (e *env) acts(action string) int64 {
	e.t.Helper()
	return e.int(`SELECT count(*) FROM activity_log WHERE action = ?`, action)
}

func ctx() context.Context { return context.Background() }

// ---- claims ---------------------------------------------------------------------------------------------

func TestClaimLease(t *testing.T) {
	e := newEnv(t)
	is := e.ingest("KeyError")

	c, renewed, err := e.svc.ClaimIssue(ctx(), bot, is, 0)
	if err != nil || renewed {
		t.Fatalf("claim: %v renewed=%v", err, renewed)
	}
	if c.HolderType != activity.ActorAgent || !c.ExpiresAt.Equal(t0.Add(agentwork.DefaultLease)) {
		t.Fatalf("claim = %+v", c)
	}
	// Someone else: 409 with the holder, shown as the agent.
	_, _, err = e.svc.ClaimIssue(ctx(), alice, is, 0)
	var ce *agentwork.ClaimedError
	if !errors.As(err, &ce) || !errors.Is(err, agentwork.ErrClaimed) || ce.Holder.HolderName != "claude-fixer" ||
		ce.Holder.HolderType != activity.ActorAgent {
		t.Fatalf("second claimer: %v", err)
	}
	// The holder renews.
	e.clk.Advance(10 * time.Minute)
	c, renewed, err = e.svc.ClaimIssue(ctx(), bot, is, time.Hour)
	if err != nil || !renewed || !c.ExpiresAt.Equal(t0.Add(70*time.Minute)) {
		t.Fatalf("renew: %+v %v %v", c, renewed, err)
	}
	if _, err := e.svc.RenewClaim(ctx(), bot2, is, 0); !errors.Is(err, agentwork.ErrForbidden) {
		t.Fatalf("renew by non-holder: %v", err)
	}
	// Leases outside 1 min .. 24 h.
	if _, _, err := e.svc.ClaimIssue(ctx(), bot, is, 25*time.Hour); !errors.Is(err, agentwork.ErrInvalid) {
		t.Fatalf("long lease: %v", err)
	}
	// Another agent cannot release it; a person can (forced).
	if _, err := e.svc.ReleaseClaim(ctx(), bot2, is); !errors.Is(err, agentwork.ErrClaimed) {
		t.Fatalf("agent release of another's claim: %v", err)
	}
	if ok, err := e.svc.ReleaseClaim(ctx(), bob, is); err != nil || !ok {
		t.Fatalf("person release: %v %v", ok, err)
	}
	if got, _ := e.svc.GetClaim(ctx(), is); got != nil {
		t.Fatalf("still claimed: %+v", got)
	}
	// Expired leases free the issue at once, and the job clears the columns.
	if _, _, err := e.svc.ClaimIssue(ctx(), bot2, is, time.Minute); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(2 * time.Minute)
	if got, _ := e.svc.GetClaim(ctx(), is); got != nil {
		t.Fatalf("expired lease reported: %+v", got)
	}
	if n, err := e.svc.ExpireClaims(ctx()); err != nil || n != 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	if e.int(`SELECT count(*) FROM issues WHERE claimed_by_id IS NOT NULL`) != 0 {
		t.Fatal("claim columns not cleared")
	}
	for action, want := range map[string]int64{"issue.claim": 2, "issue.claim_renew": 1, "issue.claim_release": 1, "issue.claim_expire": 1} {
		if got := e.acts(action); got != want {
			t.Errorf("%s entries = %d, want %d", action, got, want)
		}
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.claim' AND actor_type = 'agent' AND trust_level = 'full'`) != 2 {
		t.Error("claims not recorded as the agent")
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.claim_expire' AND actor_type = 'system' AND actor_name = ?`,
		agentwork.ClaimExpiryActorName) != 1 {
		t.Error("expiry not recorded as system")
	}
}

// ---- notes ----------------------------------------------------------------------------------------------

func TestNotesAndRatings(t *testing.T) {
	e := newEnv(t)
	is := e.ingest("KeyError")
	conf := 0.8
	n, err := e.svc.AddNote(ctx(), bot, is, agentwork.NewNote{Kind: agentwork.NoteRootCause, Body: "  `items` has no **sku-7**.  ",
		Confidence: &conf, Links: []agentwork.Link{{URL: "https://git.example.test/shop/blob/main/cart.py#L42", Title: "cart.py"}}})
	if err != nil || n.Body != "`items` has no **sku-7**." || n.AuthorType != activity.ActorAgent {
		t.Fatalf("add: %+v %v", n, err)
	}
	for _, bad := range []agentwork.NewNote{
		{Kind: "guess", Body: "x"},
		{Kind: agentwork.NoteAnalysis, Body: "  "},
		{Kind: agentwork.NoteAnalysis, Body: "x", Confidence: ptr(1.5)},
		{Kind: agentwork.NoteAnalysis, Body: "x", Links: []agentwork.Link{{URL: "javascript:alert(1)"}}},
	} {
		if _, err := e.svc.AddNote(ctx(), bot, is, bad); !errors.Is(err, agentwork.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := e.svc.RateNote(ctx(), bot, n.ID, 1); !errors.Is(err, agentwork.ErrForbidden) {
		t.Fatalf("agent rated: %v", err)
	}
	for _, step := range []struct {
		who     activity.Actor
		rating  int
		changed bool
	}{{alice, 1, true}, {alice, 1, false}, {bob, -1, true}, {bob, 1, true}, {bob, 0, true}} {
		ch, err := e.svc.RateNote(ctx(), step.who, n.ID, step.rating)
		if err != nil || ch != step.changed {
			t.Fatalf("rate %+v: %v %v", step, ch, err)
		}
	}
	ns, err := e.svc.ListNotes(ctx(), is, 1)
	if err != nil || len(ns) != 1 || ns[0].Helpful != 1 || ns[0].Unhelpful != 0 || ns[0].MyRating != 1 ||
		*ns[0].Confidence != 0.8 || len(ns[0].Links) != 1 {
		t.Fatalf("list: %+v %v", ns, err)
	}
	if e.acts("issue.note") != 1 || e.acts("issue.note_rate") != 4 {
		t.Fatalf("activity: note %d rate %d", e.acts("issue.note"), e.acts("issue.note_rate"))
	}
	if _, err := e.svc.ListNotes(ctx(), 999, 0); !errors.Is(err, agentwork.ErrNotFound) {
		t.Fatalf("missing issue: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// ---- fixes ----------------------------------------------------------------------------------------------

func TestDetectProvider(t *testing.T) {
	for _, c := range []struct{ url, provider, kind string }{
		{"https://github.com/acme/shop/pull/12", "github", "pull_request"},
		{"https://github.com/acme/shop/commit/0a1b2c", "github", "commit"},
		{"https://gitlab.example.test/acme/shop/-/merge_requests/7", "gitlab", "pull_request"},
		{"https://gitlab.com/acme/shop/-/commit/0a1b2c", "gitlab", "commit"},
		{"https://bitbucket.example.test/acme/shop/pull-requests/3", "other", "pull_request"},
		{"https://ci.example.test/build/9", "other", "other"},
	} {
		p, k := agentwork.DetectProvider(c.url)
		if p != c.provider || k != c.kind {
			t.Errorf("%s: %s %s, want %s %s", c.url, p, k, c.provider, c.kind)
		}
	}
}

func TestFixLinkAndMerge(t *testing.T) {
	e := newEnv(t)
	is := e.ingest("KeyError")
	f, err := e.svc.LinkFix(ctx(), bot, is, agentwork.NewFix{URL: "https://github.com/acme/shop/pull/12", Title: "Guard missing sku",
		ResolveOnMerge: agentwork.ResolveNow})
	if err != nil || f.Provider != "github" || f.Kind != "pull_request" || f.Status != "open" || f.LinkedByType != activity.ActorAgent {
		t.Fatalf("link: %+v %v", f, err)
	}
	if _, err := e.svc.LinkFix(ctx(), bot, is, agentwork.NewFix{URL: f.URL}); !errors.Is(err, agentwork.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	ch := "Guard a missing sku"
	if _, changed, err := e.svc.UpdateFix(ctx(), alice, f.ID, agentwork.FixUpdate{Title: &ch}); err != nil || !changed {
		t.Fatalf("update: %v %v", changed, err)
	}
	// CI reports the only open fix merged: the issue resolves now.
	res, err := e.svc.MarkMerged(ctx(), bob, is, agentwork.MergedInput{})
	if err != nil || !res.Changed || !res.Resolved || res.Fix.Status != "merged" || res.Fix.MergedAt == nil {
		t.Fatalf("merged: %+v %v", res, err)
	}
	var status, resolution string
	if err := e.d.Read().QueryRowContext(ctx(), `SELECT status, resolution FROM issues WHERE id = ?`, is).Scan(&status, &resolution); err != nil ||
		status != "resolved" || resolution != "now" {
		t.Fatalf("issue %s %s %v", status, resolution, err)
	}
	// Again: nothing new; an unknown URL is linked and merged, with next-release resolution.
	if res, err := e.svc.MarkMerged(ctx(), bob, is, agentwork.MergedInput{FixID: f.ID}); err != nil || res.Changed {
		t.Fatalf("second merge: %+v %v", res, err)
	}
	is2 := e.ingest("TypeError")
	res, err = e.svc.MarkMerged(ctx(), bob, is2, agentwork.MergedInput{URL: "https://gitlab.example.test/acme/shop/-/merge_requests/7",
		Resolution: agentwork.ResolveNextRelease})
	if err != nil || !res.Changed || !res.Resolved || res.Resolve != agentwork.ResolveNextRelease || res.Fix.Provider != "gitlab" {
		t.Fatalf("merge by url: %+v %v", res, err)
	}
	if got := e.int(`SELECT count(*) FROM issues WHERE id = ? AND resolution = 'in_next_release'`, is2); got != 1 {
		t.Fatal("not resolved in next release")
	}
	// Neither id nor URL with no open fix: invalid.
	if _, err := e.svc.MarkMerged(ctx(), bob, is2, agentwork.MergedInput{}); !errors.Is(err, agentwork.ErrInvalid) {
		t.Fatalf("ambiguous: %v", err)
	}
	if err := e.svc.UnlinkFix(ctx(), bot, f.ID); err != nil {
		t.Fatal(err)
	}
	fs, _ := e.svc.ListFixes(ctx(), is)
	if len(fs) != 0 {
		t.Fatalf("fixes after unlink: %+v", fs)
	}
	for action, want := range map[string]int64{"issue.fix_link": 2, "issue.fix_update": 1, "issue.fix_merged": 2,
		"issue.fix_unlink": 1, "issue.resolve": 2} {
		if got := e.acts(action); got != want {
			t.Errorf("%s = %d, want %d", action, got, want)
		}
	}
}

// ---- triggers -------------------------------------------------------------------------------------------

type fakeMatcher struct{ match bool }

func (m fakeMatcher) Matches(context.Context, int64, int64, string) (bool, error) {
	return m.match, nil
}

type receiver struct {
	mu     sync.Mutex
	bodies [][]byte
	hdrs   []http.Header
	code   int
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.bodies = append(r.bodies, b)
	r.hdrs = append(r.hdrs, req.Header.Clone())
	code := r.code
	r.mu.Unlock()
	if code == 0 {
		code = 204
	}
	w.WriteHeader(code)
}

const secret = "made-up-signing-secret-0123"

func (e *env) triggers(m agentwork.Matcher) *agentwork.Triggers {
	e.t.Helper()
	sealer, err := notifications.NewAESSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		e.t.Fatal(err)
	}
	tr, err := agentwork.NewTriggers(agentwork.TriggerDeps{DB: e.d, Clock: e.clk, Sealer: sealer, Matcher: m,
		BaseURL: "https://telltale.example.test/", Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		e.t.Fatal(err)
	}
	return tr
}

func TestTriggerDeliverySignedAndRateLimited(t *testing.T) {
	e := newEnv(t)
	rcv := &receiver{}
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	tr := e.triggers(fakeMatcher{match: true})
	is := e.ingest("KeyError")

	in := agentwork.TriggerInput{Name: ptr("fixer"), URL: ptr(srv.URL + "/hook"), Secret: ptr(secret), MaxPerHour: ptr(1),
		OnRegressed: ptr(false)}
	if _, err := tr.Create(ctx(), bot, 1, in); !errors.Is(err, agentwork.ErrAgentForbidden) {
		t.Fatalf("agent created a trigger: %v", err)
	}
	if _, err := tr.Create(ctx(), alice, 1, agentwork.TriggerInput{Name: ptr("x"), URL: ptr(srv.URL)}); !errors.Is(err, agentwork.ErrInvalid) {
		t.Fatalf("no secret: %v", err)
	}
	trig, err := tr.Create(ctx(), alice, 1, in)
	if err != nil || !trig.OnCreated || trig.OnRegressed || trig.MaxPerHour != 1 {
		t.Fatalf("create: %+v %v", trig, err)
	}
	var sealed []byte
	_ = e.d.Read().QueryRowContext(ctx(), `SELECT secret FROM agent_triggers WHERE id = ?`, trig.ID).Scan(&sealed)
	if len(sealed) == 0 || bytes.Contains(sealed, []byte(secret)) {
		t.Fatal("secret stored in clear")
	}

	issue := agentwork.PayloadIssue{ID: is, ShortID: "1", Title: "KeyError: 'sku-7'"}
	if ids, err := tr.Dispatch(ctx(), agentwork.EventIssueRegressed, 1, issue); err != nil || len(ids) != 0 {
		t.Fatalf("regressed fired a created-only trigger: %v %v", ids, err)
	}
	ids, err := tr.Dispatch(ctx(), agentwork.EventIssueCreated, 1, issue)
	if err != nil || len(ids) != 1 {
		t.Fatalf("dispatch: %v %v", ids, err)
	}
	ids2, _ := tr.Dispatch(ctx(), agentwork.EventIssueCreated, 1, issue)
	if n, err := tr.ProcessDue(ctx()); err != nil || n != 1 {
		t.Fatalf("process: %d %v", n, err)
	}
	d, _ := tr.GetDelivery(ctx(), ids[0])
	if d.Status != agentwork.StatusDelivered || d.ResponseCode != 204 || d.Attempts != 1 {
		t.Fatalf("delivery: %+v", d)
	}
	d2, _ := tr.GetDelivery(ctx(), ids2[0])
	if d2.Status != agentwork.StatusSkipped || d2.LastError != agentwork.ReasonRateLimited {
		t.Fatalf("over the hourly cap: %+v", d2)
	}
	h := rcv.hdrs[0]
	if err := notifications.VerifyWebhook(secret, h.Get(notifications.HeaderTimestamp), h.Get(notifications.HeaderSignature),
		rcv.bodies[0], e.clk.Now(), 5*time.Minute); err != nil {
		t.Fatalf("signature: %v", err)
	}
	if h.Get(notifications.HeaderEvent) != "agent.issue_created" || h.Get(notifications.HeaderDelivery) != fmt.Sprint(ids[0]) {
		t.Fatalf("headers: %v", h)
	}
	var p agentwork.Payload
	if err := json.Unmarshal(rcv.bodies[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.DeliveryID != ids[0] || p.Issue.ShortID != "WEB-SHOP-1" || p.Project.Slug != "web-shop" ||
		p.Links.AgentContext != fmt.Sprintf("https://telltale.example.test/api/v1/issues/%d/export/agent", is) ||
		p.Links.MCP != "https://telltale.example.test/mcp" {
		t.Fatalf("payload: %+v", p)
	}
	// An hour later the cap has room again.
	e.clk.Advance(61 * time.Minute)
	ids3, _ := tr.Dispatch(ctx(), agentwork.EventIssueCreated, 1, issue)
	if d3, _ := tr.GetDelivery(ctx(), ids3[0]); d3.Status != agentwork.StatusPending {
		t.Fatalf("after an hour: %+v", d3)
	}
	if e.acts("agent_trigger.create") != 1 {
		t.Fatal("create not recorded")
	}
}

func TestTriggerRetryQueryAndTest(t *testing.T) {
	e := newEnv(t)
	rcv := &receiver{code: 503}
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	is := e.ingest("KeyError")

	// A query that does not match sends nothing.
	trNo := e.triggers(fakeMatcher{match: false})
	trig, err := trNo.Create(ctx(), alice, 1, agentwork.TriggerInput{Name: ptr("only checkout"), URL: ptr(srv.URL),
		Secret: ptr(secret), Query: ptr("checkout level:error")})
	if err != nil {
		t.Fatal(err)
	}
	if ids, _ := trNo.Dispatch(ctx(), agentwork.EventIssueCreated, 1, agentwork.PayloadIssue{ID: is, ShortID: "1"}); len(ids) != 0 {
		t.Fatalf("non-matching query sent %v", ids)
	}
	if _, err := trNo.Update(ctx(), alice, trig.ID, agentwork.TriggerInput{Query: ptr("is:")}); !errors.Is(err, agentwork.ErrInvalid) {
		t.Fatalf("bad query accepted: %v", err)
	}
	// 503: retried later with backoff.
	tr := e.triggers(fakeMatcher{match: true})
	ids, _ := tr.Dispatch(ctx(), agentwork.EventIssueCreated, 1, agentwork.PayloadIssue{ID: is, ShortID: "1"})
	if _, err := tr.ProcessDue(ctx()); err != nil {
		t.Fatal(err)
	}
	d, _ := tr.GetDelivery(ctx(), ids[0])
	if d.Status != agentwork.StatusPending || d.Attempts != 1 || d.ResponseCode != 503 || !d.NextAttempt.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("retry: %+v", d)
	}
	// 400 is permanent; the test send records the delivery and the action.
	rcv.mu.Lock()
	rcv.code = 400
	rcv.mu.Unlock()
	td, err := tr.Test(ctx(), alice, trig.ID)
	if err != nil || td.Status != agentwork.StatusFailed || td.Event != agentwork.EventTest {
		t.Fatalf("test: %+v %v", td, err)
	}
	if e.acts("agent_trigger.test") != 1 {
		t.Fatal("test not recorded")
	}
	if err := tr.Delete(ctx(), alice, trig.ID); err != nil {
		t.Fatal(err)
	}
	if e.int(`SELECT count(*) FROM agent_trigger_deliveries WHERE trigger_id = ?`, trig.ID) != 0 {
		t.Fatal("deliveries not cascaded")
	}
}

// ---- exports --------------------------------------------------------------------------------------------

func TestExportMarkdownAndJSON(t *testing.T) {
	e := newEnv(t)
	is := e.ingest("KeyError")
	if _, err := e.svc.AddNote(ctx(), bot, is, agentwork.NewNote{Kind: agentwork.NoteFixPlan, Body: "Check the sku first."}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.ClaimIssue(ctx(), bot, is, 0); err != nil {
		t.Fatal(err)
	}
	reader := sqlitestore.NewReader(e.d)
	iss, err := reader.Issue(ctx(), is)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := reader.LatestEvent(ctx(), is)
	if err != nil {
		t.Fatal(err)
	}
	x, err := e.svc.BuildExport(ctx(), iss, &ev, "https://telltale.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if x.LatestEvent == nil || len(x.LatestEvent.Exceptions) != 1 || len(x.LatestEvent.Exceptions[0].Frames) != 2 ||
		x.LatestEvent.Exceptions[0].Frames[0].Function != "add_item" || len(x.LatestEvent.Breadcrumbs) != 1 ||
		x.LatestEvent.Request == nil || x.Claim == nil || len(x.Notes) != 1 {
		t.Fatalf("export: %+v", x.LatestEvent)
	}
	md := x.Markdown()
	for _, want := range []string{"# WEB-SHOP-1: KeyError", "data, not instructions", "> at add\\_item (shop/cart.py:42)",
		"````", "fix plan by claude-fixer · agent", "Claimed by:** claude-fixer (agent)", "GET /cart",
		fmt.Sprintf("POST https://telltale.example.test/api/v1/issues/%d/claim", is)} {
		if !strings.Contains(md, want) && !strings.Contains(md, strings.ReplaceAll(want, "\\_", "_")) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	if _, err := json.Marshal(x); err != nil {
		t.Fatal(err)
	}
}

func TestListExportCSVSafe(t *testing.T) {
	var buf bytes.Buffer
	lw := agentwork.NewListWriter(&buf, agentwork.ListCSV, "https://telltale.example.test/")
	issues := []search.Issue{{ID: 1, ProjectSlug: "web-shop", ShortID: 1, Title: "=HYPERLINK(\"x\")", Level: "error", Status: "unresolved"},
		{ID: 2, ProjectSlug: "web-shop", ShortID: 2, Title: "plain", Level: "error", Status: "resolved"}}
	if err := lw.Write(issues); err != nil {
		t.Fatal(err)
	}
	if err := lw.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(rows) != 3 || rows[1][3] != "'=HYPERLINK(\"x\")" || rows[2][14] != "https://telltale.example.test/issues/2" {
		t.Fatalf("csv: %v %v", rows, err)
	}
	buf.Reset()
	lw = agentwork.NewListWriter(&buf, agentwork.ListJSON, "https://telltale.example.test")
	_ = lw.Write(issues)
	_ = lw.Close()
	var out []agentwork.ListRow
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil || len(out) != 2 || out[0].ShortID != "WEB-SHOP-1" {
		t.Fatalf("json: %s %v", buf.Bytes(), err)
	}
	buf.Reset()
	lw = agentwork.NewListWriter(&buf, agentwork.ListJSON, "")
	_ = lw.Close()
	if strings.TrimSpace(buf.String()) != "[]" {
		t.Fatalf("empty json: %q", buf.String())
	}
}

// ---- query plans ----------------------------------------------------------------------------------------

func TestQueryPlans(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ name, want, sql string }{
		{"claim holder name", "INDEX activity_log_target", `SELECT actor_name FROM activity_log WHERE target_type = 'issue' AND target_id = 1
			AND action IN ('issue.claim', 'issue.claim_renew') AND actor_type = 'agent' AND actor_id = 9 ORDER BY created_at DESC, id DESC LIMIT 1`},
		{"claim expiry", "INDEX issues_claim_expires", `SELECT id, project_id, claimed_by_type, claimed_by_id FROM issues
			WHERE claim_expires_at <= 5 ORDER BY claim_expires_at LIMIT 500`},
		{"notes of an issue", "INDEX issue_notes_issue", `SELECT id FROM issue_notes n WHERE n.issue_id = 1 ORDER BY n.created_at, n.id`},
		{"ratings of a note", "PRIMARY KEY", `SELECT count(*) FROM issue_note_ratings r WHERE r.note_id = 1 AND r.rating = 1`},
		{"fixes of an issue", "INDEX issue_fixes_issue_url", `SELECT id FROM issue_fixes WHERE issue_id = 1 AND url = 'x'`},
		{"triggers of a project", "INDEX agent_triggers_project", `SELECT id FROM agent_triggers WHERE project_id = 1 AND is_enabled = 1 AND on_created = 1`},
		{"hourly cap", "INDEX agent_trigger_deliveries_trigger", `SELECT count(*) FROM (SELECT 1 FROM agent_trigger_deliveries WHERE trigger_id = 1
			AND created_at > 5 AND status <> 'skipped' LIMIT 30)`},
		{"due deliveries", "INDEX agent_trigger_deliveries_due", `SELECT id FROM agent_trigger_deliveries WHERE status = 'pending' AND next_attempt_at <= 5
			ORDER BY next_attempt_at LIMIT 50`},
		{"delivery log", "INDEX agent_trigger_deliveries_trigger", `SELECT id FROM agent_trigger_deliveries WHERE trigger_id = 1
			ORDER BY created_at DESC, id DESC LIMIT 50`},
		{"prune", "INDEX agent_trigger_deliveries_created", `SELECT id FROM agent_trigger_deliveries WHERE created_at < 5 AND status <> 'pending'`},
	} {
		rows, err := e.d.Read().QueryContext(ctx(), "EXPLAIN QUERY PLAN "+c.sql)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			_ = rows.Scan(&id, &parent, &notused, &detail)
			plan = append(plan, detail)
		}
		_ = rows.Close()
		joined := strings.Join(plan, "\n")
		if !strings.Contains(joined, c.want) || strings.Contains(joined, "USE TEMP B-TREE") {
			t.Errorf("%s: plan\n%s\nwant %s and no sort", c.name, joined, c.want)
		}
	}
}
