package tokens

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var (
	ctx   = context.Background()
	start = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
)

func setup(t *testing.T, o Options) (*Service, *db.DB, *clock.Fake) {
	t.Helper()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(start)
	o.Clock = clk
	return New(d, o), d, clk
}

func creator(clk clock.Clock) Creator {
	return Creator{UserID: 7, Name: "test-admin", Via: activity.ViaUI, ReauthAt: clk.Now().Add(-time.Minute)}
}

func mustCreate(t *testing.T, s *Service, clk clock.Clock, in CreateInput) Created {
	t.Helper()
	c, err := s.Create(ctx, creator(clk), in)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return c
}

func apiInput() CreateInput {
	return CreateInput{Kind: KindAPI, Name: "deploy-bot", Scopes: []Scope{ScopeReleasesWrite, ScopeSourcemapsWrite}}
}

func agentInput(trust string) CreateInput {
	return CreateInput{Kind: KindAgent, Name: "fixer-agent", Scopes: []Scope{ScopeIssuesWrite, ScopeCommentsWrite}, TrustLevel: trust}
}

func TestCreateAuthenticateRevoke(t *testing.T) {
	s, _, clk := setup(t, Options{})
	c := mustCreate(t, s, clk, apiInput())
	if c.Token.ID == 0 || c.Token.RateLimitPerMinute != DefaultAPIRateLimit || c.Token.DailyActionBudget != nil {
		t.Fatalf("token = %+v", c.Token)
	}
	p, err := s.Authenticate(ctx, c.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if p.TokenID != c.Token.ID || p.Kind != KindAPI || p.Name != "deploy-bot" || p.CreatedByUserID != 7 {
		t.Fatalf("principal = %+v", p)
	}
	if !p.Has(ScopeReleasesWrite) || p.Has(ScopeIssuesRead) {
		t.Fatalf("scopes = %v", p.Scopes)
	}

	list, err := s.List(ctx, "", false)
	if err != nil || len(list) != 1 || list[0].Prefix != c.Token.Prefix {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if err := s.Revoke(ctx, activity.UserActor(7, "test-admin", activity.ViaUI), c.Token.ID); err != nil {
		t.Fatal(err)
	}
	// Revoke drops the cached principal at once.
	if _, err := s.Authenticate(ctx, c.Secret); !errors.Is(err, ErrRevoked) || !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("after revoke: %v", err)
	}
	// Idempotent, no second entry.
	if err := s.Revoke(ctx, activity.UserActor(7, "test-admin", activity.ViaUI), c.Token.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(ctx, "", false); len(list) != 0 {
		t.Fatalf("revoked token listed: %+v", list)
	}
	if list, _ := s.List(ctx, KindAPI, true); len(list) != 1 || list[0].RevokedAt == nil {
		t.Fatalf("List(includeRevoked) = %+v", list)
	}
	if err := s.Revoke(ctx, activity.UserActor(7, "test-admin", activity.ViaUI), 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke missing: %v", err)
	}
	if err := s.Revoke(ctx, activity.AgentActor(1, "a", activity.ViaMCP, activity.TrustFull), c.Token.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent revoke: %v", err)
	}
}

func TestActivityEntries(t *testing.T) {
	s, d, clk := setup(t, Options{})
	c := mustCreate(t, s, clk, agentInput(""))
	if err := s.Revoke(ctx, activity.UserActor(7, "test-admin", activity.ViaUI), c.Token.ID); err != nil {
		t.Fatal(err)
	}
	_ = s.Revoke(ctx, activity.UserActor(7, "test-admin", activity.ViaUI), c.Token.ID)
	rows, err := d.Read().QueryContext(ctx, `SELECT action, actor_type, actor_id, via, target_type, target_id, details
		FROM activity_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action, at, via, tt, details string
		var aid, tid int64
		if err := rows.Scan(&action, &at, &aid, &via, &tt, &tid, &details); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
		if at != "user" || aid != 7 || via != "ui" || tt != "token" || tid != c.Token.ID {
			t.Errorf("%s: actor %s/%d via %s target %s/%d", action, at, aid, via, tt, tid)
		}
		if strings.Contains(details, c.Secret[len(c.Token.Prefix):]) {
			t.Errorf("%s details contain the secret: %s", action, details)
		}
		if action == "token.create" && !strings.Contains(details, `"trust_level":"approval"`) {
			t.Errorf("create details: %s", details)
		}
	}
	if strings.Join(actions, ",") != "token.create,token.revoke" {
		t.Fatalf("actions = %v", actions)
	}
}

func TestHashOnlyStorage(t *testing.T) {
	s, d, clk := setup(t, Options{})
	c := mustCreate(t, s, clk, agentInput(activity.TrustFull))
	var hash []byte
	var dump string
	if err := d.Read().QueryRowContext(ctx, `SELECT secret_hash,
		kind || name || prefix || scopes || coalesce(trust_level, '') || created_by_name FROM tokens WHERE id = ?`,
		c.Token.ID).Scan(&hash, &dump); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(c.Secret))
	if string(hash) != string(want[:]) {
		t.Fatal("secret_hash is not SHA-256 of the token")
	}
	secretPart := c.Secret[len(c.Token.Prefix):]
	if strings.Contains(dump, secretPart) || strings.Contains(dump, secretPart[:16]) {
		t.Fatalf("plaintext secret stored: %s", dump)
	}
	// The display prefix is not part of the secret material, only of the token string.
	if !strings.HasPrefix(c.Secret, c.Token.Prefix) || len(secretPart) != secretLen {
		t.Fatalf("secret %q prefix %q", c.Secret, c.Token.Prefix)
	}
	// Get never exposes a hash; Token has no such field. Listing shows the prefix only.
	got, err := s.Get(ctx, c.Token.ID)
	if err != nil || got.Prefix != c.Token.Prefix {
		t.Fatalf("Get = %+v, %v", got, err)
	}
}

func TestPrefixKinds(t *testing.T) {
	s, _, clk := setup(t, Options{})
	api := mustCreate(t, s, clk, apiInput())
	agent := mustCreate(t, s, clk, agentInput(""))
	if !strings.HasPrefix(api.Secret, PrefixAPI) || !strings.HasPrefix(api.Token.Prefix, PrefixAPI) || len(api.Token.Prefix) != len(PrefixAPI)+8 {
		t.Fatalf("api %q / %q", api.Secret, api.Token.Prefix)
	}
	if !strings.HasPrefix(agent.Secret, PrefixAgent) || len(agent.Token.Prefix) != len(PrefixAgent)+8 {
		t.Fatalf("agent %q / %q", agent.Secret, agent.Token.Prefix)
	}
	if len(api.Secret) != len(PrefixAPI)+60 || len(agent.Secret) != len(PrefixAgent)+60 {
		t.Fatalf("lengths %d %d", len(api.Secret), len(agent.Secret))
	}
	p, err := s.Authenticate(ctx, agent.Secret)
	if err != nil || p.Kind != KindAgent || p.TrustLevel != activity.TrustApproval || p.DailyActionBudget != DefaultAgentBudget {
		t.Fatalf("agent principal %+v, %v", p, err)
	}
	body := api.Secret[len(PrefixAPI):]
	for name, bad := range map[string]string{
		"empty":          "",
		"no prefix":      body,
		"swapped kind":   PrefixAgent + body,
		"short":          api.Secret[:len(api.Secret)-1],
		"long":           api.Secret + "A",
		"lower case":     PrefixAPI + strings.ToLower(body),
		"bad alphabet":   PrefixAPI + body[:len(body)-1] + "1",
		"last char flip": PrefixAPI + body[:len(body)-1] + flip(body[len(body)-1]),
		"bearer":         "Bearer " + api.Secret,
	} {
		if _, err := s.Authenticate(ctx, bad); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func flip(b byte) string {
	if b == 'A' {
		return "B"
	}
	return "A"
}

func TestCreateRequiresReauth(t *testing.T) {
	s, _, clk := setup(t, Options{})
	c := creator(clk)
	for name, at := range map[string]time.Time{
		"never":  {},
		"stale":  clk.Now().Add(-ReauthWindow - time.Second),
		"future": clk.Now().Add(time.Hour),
	} {
		c.ReauthAt = at
		if _, err := s.Create(ctx, c, apiInput()); !errors.Is(err, ErrReauthRequired) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c.ReauthAt = clk.Now().Add(-ReauthWindow + time.Second)
	if _, err := s.Create(ctx, c, apiInput()); err != nil {
		t.Fatal(err)
	}
}

func TestCreateValidation(t *testing.T) {
	s, _, clk := setup(t, Options{})
	neg := -1
	past := clk.Now().Add(-time.Hour)
	five := 5
	cases := map[string]CreateInput{
		"no kind":            {Name: "x", Scopes: []Scope{ScopeOrgRead}},
		"no name":            {Kind: KindAPI, Name: "  ", Scopes: []Scope{ScopeOrgRead}},
		"long name":          {Kind: KindAPI, Name: strings.Repeat("n", 101), Scopes: []Scope{ScopeOrgRead}},
		"no scopes":          {Kind: KindAPI, Name: "x"},
		"unknown scope":      {Kind: KindAPI, Name: "x", Scopes: []Scope{"issues:delete"}},
		"agent admin":        {Kind: KindAgent, Name: "x", Scopes: []Scope{ScopeAdmin}},
		"bad trust":          {Kind: KindAgent, Name: "x", Scopes: []Scope{ScopeOrgRead}, TrustLevel: "root"},
		"api trust":          {Kind: KindAPI, Name: "x", Scopes: []Scope{ScopeOrgRead}, TrustLevel: activity.TrustFull},
		"api budget":         {Kind: KindAPI, Name: "x", Scopes: []Scope{ScopeOrgRead}, DailyActionBudget: &five},
		"negative budget":    {Kind: KindAgent, Name: "x", Scopes: []Scope{ScopeOrgRead}, DailyActionBudget: &neg},
		"negative rate":      {Kind: KindAPI, Name: "x", Scopes: []Scope{ScopeOrgRead}, RateLimitPerMinute: -3},
		"expiry in the past": {Kind: KindAPI, Name: "x", Scopes: []Scope{ScopeOrgRead}, ExpiresAt: &past},
	}
	for name, in := range cases {
		if _, err := s.Create(ctx, creator(clk), in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := mustCreate(t, s, clk, CreateInput{Kind: KindAPI, Name: "admin-cli",
		Scopes: []Scope{ScopeAdmin, ScopeOrgRead, ScopeOrgRead}})
	if len(c.Token.Scopes) != 2 || c.Token.Scopes[0] != ScopeOrgRead {
		t.Fatalf("scopes not normalised: %v", c.Token.Scopes)
	}
}

func TestExpiry(t *testing.T) {
	s, _, clk := setup(t, Options{})
	exp := clk.Now().Add(time.Hour)
	in := apiInput()
	in.ExpiresAt = &exp
	c := mustCreate(t, s, clk, in)
	if _, err := s.Authenticate(ctx, c.Secret); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour) // cached entry, still rejected
	if _, err := s.Authenticate(ctx, c.Secret); !errors.Is(err, ErrExpired) {
		t.Fatalf("cached expired: %v", err)
	}
	if _, err := s.Authenticate(ctx, c.Secret); !errors.Is(err, ErrExpired) {
		t.Fatalf("loaded expired: %v", err)
	}
}

type fakeUsers map[int64]bool

func (f fakeUsers) UserActive(_ context.Context, id int64) (bool, error) { return f[id], nil }

func TestDisabledCreator(t *testing.T) {
	users := fakeUsers{7: true}
	s, _, clk := setup(t, Options{Users: users})
	c := mustCreate(t, s, clk, apiInput())
	if _, err := s.Authenticate(ctx, c.Secret); err != nil {
		t.Fatal(err)
	}
	users[7] = false
	if _, err := s.Authenticate(ctx, c.Secret); err != nil {
		t.Fatalf("cached principal should still pass until invalidated: %v", err)
	}
	s.InvalidateUser(7)
	if _, err := s.Authenticate(ctx, c.Secret); !errors.Is(err, ErrCreatorDisabled) {
		t.Fatalf("after InvalidateUser: %v", err)
	}
}

func TestCacheTTLAndLookups(t *testing.T) {
	s, d, clk := setup(t, Options{CacheTTL: 30 * time.Second})
	c := mustCreate(t, s, clk, apiInput())
	if _, err := s.Authenticate(ctx, c.Secret); err != nil {
		t.Fatal(err)
	}
	// A revoke behind the service's back (another process, a restore) shows up after the TTL.
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked_at = 1 WHERE id = ?`, c.Token.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, c.Secret); err != nil {
		t.Fatalf("within TTL: %v", err)
	}
	clk.Advance(31 * time.Second)
	if _, err := s.Authenticate(ctx, c.Secret); !errors.Is(err, ErrRevoked) {
		t.Fatalf("after TTL: %v", err)
	}
}

func TestAuthenticateQueryPlan(t *testing.T) {
	_, d, _ := setup(t, Options{})
	plan := explain(t, d, `SELECT `+tokenColumns+` FROM tokens WHERE secret_hash = ?`, make([]byte, 32))
	if !strings.Contains(plan, "USING INDEX tokens_secret_hash (secret_hash=?)") {
		t.Fatalf("plan:\n%s", plan)
	}
}

func explain(t *testing.T, d *db.DB, q string, args ...any) string {
	t.Helper()
	rows, err := d.Read().QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, nu int
		var detail string
		if err := rows.Scan(&id, &parent, &nu, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	return strings.Join(lines, "\n")
}

func TestLastUsedFlushedAtMostOncePerMinute(t *testing.T) {
	s, d, clk := setup(t, Options{})
	c := mustCreate(t, s, clk, apiInput())
	lastUsed := func() int64 {
		var v *int64
		if err := d.Read().QueryRowContext(ctx, `SELECT last_used_at FROM tokens WHERE id = ?`, c.Token.ID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v == nil {
			return 0
		}
		return *v
	}
	if _, err := s.Authenticate(ctx, c.Secret); err != nil {
		t.Fatal(err)
	}
	first := clk.Now()
	if tok, _ := s.Get(ctx, c.Token.ID); tok.LastUsedAt == nil || !tok.LastUsedAt.Equal(first) {
		t.Fatalf("unflushed use not shown: %+v", tok.LastUsedAt)
	}
	if err := s.FlushLastUsed(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); got != first.UnixMilli() {
		t.Fatalf("last_used_at = %d, want %d", got, first.UnixMilli())
	}
	clk.Advance(30 * time.Second)
	_, _ = s.Authenticate(ctx, c.Secret)
	if len(s.used) != 0 {
		t.Fatal("a use within the minute was queued for writing")
	}
	clk.Advance(31 * time.Second)
	_, _ = s.Authenticate(ctx, c.Secret)
	if err := s.FlushLastUsed(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); got != clk.Now().UnixMilli() {
		t.Fatalf("second minute: last_used_at = %d", got)
	}
	// Run flushes on shutdown.
	clk.Advance(2 * time.Minute)
	_, _ = s.Authenticate(ctx, c.Secret)
	rctx, cancel := context.WithCancel(ctx)
	cancel()
	s.Run(rctx, time.Hour)
	if got := lastUsed(); got != clk.Now().UnixMilli() {
		t.Fatalf("Run did not flush on exit: %d", got)
	}
}

func TestRateLimitFakeClock(t *testing.T) {
	in := agentInput(activity.TrustFull)
	in.RateLimitPerMinute = 3
	s, _, clk := setup(t, Options{})
	c := mustCreate(t, s, clk, in)
	p, err := s.Authenticate(ctx, c.Secret)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if ok, _ := s.Allow(p); !ok {
			t.Fatalf("request %d refused", i)
		}
	}
	ok, wait := s.Allow(p)
	if ok || wait != 20*time.Second {
		t.Fatalf("4th: ok=%v wait=%v, want refused, 20s", ok, wait)
	}
	clk.Advance(19 * time.Second)
	if ok, _ := s.Allow(p); ok {
		t.Fatal("allowed before a token refilled")
	}
	clk.Advance(time.Second)
	if ok, _ := s.Allow(p); !ok {
		t.Fatal("refused after refill")
	}
	// Tokens are independent.
	other := mustCreate(t, s, clk, apiInput())
	po, _ := s.Authenticate(ctx, other.Secret)
	if ok, _ := s.Allow(po); !ok {
		t.Fatal("other token limited")
	}
	// A long idle refills only to capacity.
	clk.Advance(time.Hour)
	for range 3 {
		if ok, _ := s.Allow(p); !ok {
			t.Fatal("refused after idle")
		}
	}
	if ok, _ := s.Allow(p); ok {
		t.Fatal("bucket exceeded capacity after idle")
	}
}

func recordAgent(t *testing.T, d *db.DB, p Principal, at time.Time, n int) {
	t.Helper()
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for range n {
			if err := activity.Record(ctx, tx, at, p.Actor(activity.ViaMCP), activity.Entry{
				Action: "issue.comment", TargetType: "issue", TargetID: 1, ProjectID: 1}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetCounting(t *testing.T) {
	five := 5
	in := agentInput(activity.TrustFull)
	in.DailyActionBudget = &five
	s, d, clk := setup(t, Options{})
	c := mustCreate(t, s, clk, in)
	p, _ := s.Authenticate(ctx, c.Secret)
	other := mustCreate(t, s, clk, agentInput(activity.TrustFull))
	po, _ := s.Authenticate(ctx, other.Secret)

	recordAgent(t, d, p, start.Add(-11*time.Hour), 10) // yesterday 23:00 UTC: not today
	recordAgent(t, d, po, start, 10)                   // another agent
	recordAgent(t, d, p, start.Add(-time.Hour), 3)

	check := func(wantLeft int, wantErr error) {
		t.Helper()
		var left int
		err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			var err error
			left, err = s.CheckBudget(ctx, tx, p)
			return err
		})
		if !errors.Is(err, wantErr) || (wantErr == nil && left != wantLeft) {
			t.Fatalf("CheckBudget = %d, %v; want %d, %v", left, err, wantLeft, wantErr)
		}
	}
	check(2, nil)
	recordAgent(t, d, p, start, 2)
	check(0, ErrBudgetExhausted)
	if n, _ := s.BudgetUsed(ctx, d.Read(), p.TokenID, 0); n != 5 {
		t.Fatalf("BudgetUsed = %d", n)
	}
	// Next UTC day resets.
	clk.Set(start.Add(14 * time.Hour))
	check(5, nil)

	// API tokens have no budget.
	api := mustCreate(t, s, clk, apiInput())
	pa, _ := s.Authenticate(ctx, api.Secret)
	if left, err := s.CheckBudget(ctx, d.Read(), pa); left != -1 || err != nil {
		t.Fatalf("api budget = %d, %v", left, err)
	}
	// Zero budget: no state changes at all.
	zero := 0
	in0 := agentInput(activity.TrustFull)
	in0.DailyActionBudget = &zero
	z := mustCreate(t, s, clk, in0)
	pz, _ := s.Authenticate(ctx, z.Secret)
	if _, err := s.CheckBudget(ctx, d.Read(), pz); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("zero budget: %v", err)
	}
}

func TestBudgetDayInOrgTimezone(t *testing.T) {
	loc := time.FixedZone("UTC+5:30", 5*3600+1800)
	s, _, _ := setup(t, Options{Day: loc})
	from, to := s.DayBounds(time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC)) // 01:30 on the 30th locally
	if !from.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, loc)) || to.Sub(from) != 24*time.Hour {
		t.Fatalf("day = %v .. %v", from, to)
	}
}

func TestBudgetQueryPlan(t *testing.T) {
	_, d, _ := setup(t, Options{})
	plan := explain(t, d, budgetQuery, 1, 0, 1, 100)
	if !strings.Contains(plan, "USING COVERING INDEX activity_log_actor (actor_type=? AND actor_id=? AND created_at>? AND created_at<?)") {
		t.Fatalf("plan:\n%s", plan)
	}
	if strings.Contains(plan, "SCAN activity_log") {
		t.Fatalf("scan:\n%s", plan)
	}
}

func TestDecideRules(t *testing.T) {
	agent := func(trust string) Principal {
		return Principal{TokenID: 1, Kind: KindAgent, Name: "a", TrustLevel: trust, Scopes: []Scope{ScopeIssuesWrite}}
	}
	api := Principal{TokenID: 2, Kind: KindAPI, Scopes: []Scope{ScopeAdmin}}
	cases := []struct {
		p      Principal
		action string
		want   Decision
	}{
		{api, "issue.resolve", Allow},
		{api, "issue.discard", Allow},
		{api, "project.delete", Allow},
		{agent(activity.TrustFull), "issue.resolve", Allow},
		{agent(activity.TrustFull), "issue.discard", Deny},
		{agent(activity.TrustFull), "project.delete", Deny},
		{agent(activity.TrustFull), "member.remove", Deny},
		{agent(activity.TrustFull), "event.delete_all", Deny},
		{agent(activity.TrustFull), "comment.delete", Deny},
		{agent(activity.TrustApproval), "issue.resolve", Propose},
		{agent(activity.TrustApproval), "issue.assign", Propose},
		{agent(activity.TrustApproval), "issue.comment", Allow},
		{agent(activity.TrustApproval), "comment.create", Allow},
		{agent(activity.TrustApproval), "note.create", Allow},
		{agent(activity.TrustApproval), "issue.note_rate", Allow},
		{agent(activity.TrustApproval), "issue.discard", Deny},
		{agent(activity.TrustApproval), "issue.notify", Propose},
		{agent(activity.TrustReadOnly), "issue.comment", Deny},
		{agent(activity.TrustReadOnly), "issue.resolve", Deny},
		{agent(""), "issue.resolve", Deny},
	}
	for _, c := range cases {
		if got := c.p.Decide(c.action); got != c.want {
			t.Errorf("%s/%s %s = %v, want %v", c.p.Kind, c.p.TrustLevel, c.action, got, c.want)
		}
		if got := c.p.RequiresApproval(c.action); got != (c.want == Propose) {
			t.Errorf("RequiresApproval(%s) = %v", c.action, got)
		}
	}
	if agent(activity.TrustFull).CanDiscardOrDelete() || !api.CanDiscardOrDelete() {
		t.Error("CanDiscardOrDelete")
	}
}

func TestScopeGrants(t *testing.T) {
	p := Principal{Scopes: []Scope{ScopeIssuesWrite, ScopeEventsRead}}
	for s, want := range map[Scope]bool{
		ScopeIssuesWrite: true, ScopeIssuesRead: true, ScopeEventsRead: true,
		ScopeProjectsRead: false, ScopeAdmin: false, ScopeCommentsWrite: false,
	} {
		if p.Has(s) != want {
			t.Errorf("Has(%s) = %v", s, !want)
		}
	}
	admin := Principal{Scopes: []Scope{ScopeAdmin}}
	for _, s := range AllScopes {
		if !admin.Has(s) {
			t.Errorf("admin lacks %s", s)
		}
	}
}

func TestActorAttribution(t *testing.T) {
	agent := Principal{TokenID: 9, Kind: KindAgent, Name: "fixer-agent", Prefix: "tt_agent_ABCDEFGH",
		TrustLevel: activity.TrustApproval, CreatedByUserID: 7, CreatedByName: "test-admin"}
	a := agent.Actor(activity.ViaMCP)
	if a.Type != activity.ActorAgent || *a.ID != 9 || a.Name != "fixer-agent" || a.Via != "mcp" || a.TrustLevel != "approval" {
		t.Fatalf("agent actor %+v", a)
	}
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	api := Principal{TokenID: 3, Kind: KindAPI, Name: "deploy-bot", Prefix: "tt_api_ABCDEFGH", CreatedByUserID: 7, CreatedByName: "test-admin"}
	for _, via := range []string{"", activity.ViaUI, activity.ViaAPI} {
		u := api.Actor(via)
		if u.Type != activity.ActorUser || *u.ID != 7 || u.Name != "test-admin" || u.Via != activity.ViaAPI || u.TrustLevel != "" {
			t.Fatalf("api actor via %q: %+v", via, u)
		}
	}
	if u := api.Actor(activity.ViaCLI); u.Via != activity.ViaCLI {
		t.Fatalf("cli via: %+v", u)
	}
	d := api.TokenDetails(map[string]any{"status": "resolved"})
	tok, _ := d["token"].(map[string]any)
	if d["status"] != "resolved" || tok["id"] != int64(3) || tok["prefix"] != "tt_api_ABCDEFGH" || tok["kind"] != "api" {
		t.Fatalf("details %+v", d)
	}
}

func TestSchemaConstraints(t *testing.T) {
	_, d, _ := setup(t, Options{})
	h := make([]byte, 32)
	bad := map[string]string{
		"agent without trust": `INSERT INTO tokens (kind, name, prefix, secret_hash, rate_limit_per_minute, daily_action_budget, created_by_user_id, created_by_name, created_at) VALUES ('agent', 'a', 'tt_agent_AAAAAAAA', ?, 1, 1, 1, 'u', 1)`,
		"api with trust":      `INSERT INTO tokens (kind, name, prefix, secret_hash, trust_level, rate_limit_per_minute, created_by_user_id, created_by_name, created_at) VALUES ('api', 'a', 'tt_api_AAAAAAAA', ?, 'full', 1, 1, 'u', 1)`,
		"api with budget":     `INSERT INTO tokens (kind, name, prefix, secret_hash, rate_limit_per_minute, daily_action_budget, created_by_user_id, created_by_name, created_at) VALUES ('api', 'a', 'tt_api_AAAAAAAA', ?, 1, 5, 1, 'u', 1)`,
		"wrong prefix":        `INSERT INTO tokens (kind, name, prefix, secret_hash, rate_limit_per_minute, created_by_user_id, created_by_name, created_at) VALUES ('api', 'a', 'tt_agent_AAAAAAAA', ?, 1, 1, 'u', 1)`,
		"short hash":          `INSERT INTO tokens (kind, name, prefix, secret_hash, rate_limit_per_minute, created_by_user_id, created_by_name, created_at) VALUES ('api', 'a', 'tt_api_AAAAAAAA', substr(?, 1, 16), 1, 1, 'u', 1)`,
		"scopes not array":    `INSERT INTO tokens (kind, name, prefix, secret_hash, scopes, rate_limit_per_minute, created_by_user_id, created_by_name, created_at) VALUES ('api', 'a', 'tt_api_AAAAAAAA', ?, '{}', 1, 1, 'u', 1)`,
	}
	for name, q := range bad {
		err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			_, err := tx.ExecContext(ctx, q, h)
			return err
		})
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
