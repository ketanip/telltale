package proposals_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

// All data here is made up (rule 10).

func setup(t *testing.T, budget proposals.Budget) (*proposals.Service, *db.DB, *clock.Fake) {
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
	clk := clock.NewFake(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	return proposals.New(d, proposals.Options{Clock: clk, Budget: budget}), d, clk
}

var agent = tokens.Principal{TokenID: 7, Kind: tokens.KindAgent, Name: "made-up-bot", TrustLevel: activity.TrustApproval,
	DailyActionBudget: 10}

func newProposal() proposals.NewProposal {
	return proposals.NewProposal{Token: agent, Via: activity.ViaMCP, Action: "issue.resolve", TargetType: "issue",
		TargetID: 42, ProjectID: 3, OperationID: "resolve-issue", Method: "post",
		PathParams: map[string]string{"issue": "42"}, Payload: json.RawMessage(`{"resolution":"now"}`)}
}

type entry struct {
	actorType, actorName, via, action, targetType string
	targetID                                      int64
	details                                       map[string]any
}

func entries(t *testing.T, d *db.DB) []entry {
	t.Helper()
	rows, err := d.Read().QueryContext(context.Background(), `SELECT actor_type, actor_name, coalesce(via, ''), action,
		target_type, coalesce(target_id, 0), details FROM activity_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		var dj string
		if err := rows.Scan(&e.actorType, &e.actorName, &e.via, &e.action, &e.targetType, &e.targetID, &dj); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(dj), &e.details)
		out = append(out, e)
	}
	return out
}

var person = activity.UserActor(1, "made-up-admin", activity.ViaUI)

func TestCreateApproveReject(t *testing.T) {
	s, d, _ := setup(t, nil)
	ctx := context.Background()
	p, err := s.Create(ctx, newProposal())
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == 0 || p.Status != proposals.StatusPending || p.Method != "POST" || p.ExpiresAt.Sub(p.CreatedAt) != proposals.TTL {
		t.Fatalf("created = %+v", p)
	}
	got, err := s.Get(ctx, p.ID)
	if err != nil || string(got.Payload) != `{"resolution":"now"}` || got.PathParams["issue"] != "42" || got.Via != "mcp" {
		t.Fatalf("get = %+v, %v", got, err)
	}

	var applied proposals.Proposal
	done, err := s.Approve(ctx, person, p.ID, "looks right", func(_ context.Context, p proposals.Proposal) (proposals.Outcome, error) {
		applied = p
		return proposals.Outcome{Applied: true, Result: map[string]any{"status": 200}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if applied.ID != p.ID || done.Status != proposals.StatusApproved || done.DecidedByName != "made-up-admin" ||
		done.DecisionNote != "looks right" || done.DecidedAt == nil || string(done.Result) != `{"status":200}` {
		t.Fatalf("approved = %+v", done)
	}
	// Decided once only.
	if _, err := s.Approve(ctx, person, p.ID, "", func(context.Context, proposals.Proposal) (proposals.Outcome, error) {
		t.Fatal("applied twice")
		return proposals.Outcome{}, nil
	}); !errors.Is(err, proposals.ErrNotPending) {
		t.Fatalf("second approve = %v", err)
	}
	if _, err := s.Reject(ctx, person, p.ID, ""); !errors.Is(err, proposals.ErrNotPending) {
		t.Fatalf("reject after approve = %v", err)
	}

	p2, _ := s.Create(ctx, newProposal())
	rej, err := s.Reject(ctx, person, p2.ID, "not yet")
	if err != nil || rej.Status != proposals.StatusRejected {
		t.Fatalf("reject = %+v, %v", rej, err)
	}

	es := entries(t, d)
	want := []string{"proposal.create", "proposal.approve", "proposal.create", "proposal.reject"}
	if len(es) != len(want) {
		t.Fatalf("entries = %+v", es)
	}
	for i, e := range es {
		if e.action != want[i] || e.targetType != "issue" || e.targetID != 42 {
			t.Fatalf("entry %d = %+v", i, e)
		}
	}
	if es[0].actorType != "agent" || es[0].via != "mcp" || es[1].actorType != "user" || es[1].details["outcome"] != "applied" {
		t.Fatalf("actors = %+v", es)
	}
	if pb, _ := es[1].details["proposed_by"].(map[string]any); pb["name"] != "made-up-bot" || pb["type"] != "agent" {
		t.Fatalf("proposed_by = %v", es[1].details)
	}
}

func TestApproveFailedAndTemporary(t *testing.T) {
	s, d, _ := setup(t, nil)
	ctx := context.Background()
	p, _ := s.Create(ctx, newProposal())
	// A temporary error keeps it pending and writes nothing.
	if _, err := s.Approve(ctx, person, p.ID, "", func(context.Context, proposals.Proposal) (proposals.Outcome, error) {
		return proposals.Outcome{}, errors.New("made-up temporary trouble")
	}); err == nil {
		t.Fatal("want the apply error")
	}
	if g, _ := s.Get(ctx, p.ID); g.Status != proposals.StatusPending {
		t.Fatalf("status = %s", g.Status)
	}
	f, err := s.Approve(ctx, person, p.ID, "", func(context.Context, proposals.Proposal) (proposals.Outcome, error) {
		return proposals.Outcome{Result: map[string]any{"status": 403, "code": "read_only"}}, nil
	})
	if err != nil || f.Status != proposals.StatusFailed || f.DecidedByUserID != 1 {
		t.Fatalf("failed = %+v, %v", f, err)
	}
	es := entries(t, d)
	if len(es) != 2 || es[1].action != "proposal.approve" || es[1].details["outcome"] != "failed" {
		t.Fatalf("entries = %+v", es)
	}
}

func TestExpiry(t *testing.T) {
	s, d, clk := setup(t, nil)
	ctx := context.Background()
	old, _ := s.Create(ctx, newProposal())
	clk.Advance(3 * 24 * time.Hour)
	fresh, _ := s.Create(ctx, newProposal())
	clk.Advance(4*24*time.Hour + time.Second) // old is now 7 days + 1 s

	// Before the sweep: shown as expired, not listed as pending.
	if g, _ := s.Get(ctx, old.ID); g.Effective(clk.Now()) != proposals.StatusExpired {
		t.Fatalf("effective = %s", g.Effective(clk.Now()))
	}
	pend, _, err := s.List(ctx, proposals.Filter{Status: proposals.StatusPending})
	if err != nil || len(pend) != 1 || pend[0].ID != fresh.ID {
		t.Fatalf("pending = %+v, %v", pend, err)
	}
	exp, _, _ := s.List(ctx, proposals.Filter{Status: proposals.StatusExpired})
	if len(exp) != 1 || exp[0].ID != old.ID {
		t.Fatalf("expired = %+v", exp)
	}
	// Approving it refuses and marks it expired.
	if _, err := s.Approve(ctx, person, old.ID, "", func(context.Context, proposals.Proposal) (proposals.Outcome, error) {
		t.Fatal("applied an expired proposal")
		return proposals.Outcome{}, nil
	}); !errors.Is(err, proposals.ErrExpired) {
		t.Fatalf("approve expired = %v", err)
	}
	if g, _ := s.Get(ctx, old.ID); g.Status != proposals.StatusExpired {
		t.Fatalf("stored status = %s", g.Status)
	}
	clk.Advance(3 * 24 * time.Hour)
	n, err := s.ExpireDue(ctx)
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	if n, _ := s.ExpireDue(ctx); n != 0 {
		t.Fatalf("second sweep = %d", n)
	}
	var sys int
	for _, e := range entries(t, d) {
		if e.action == "proposal.expire" {
			if e.actorType != "system" || e.actorName != "proposals" {
				t.Fatalf("expire entry = %+v", e)
			}
			sys++
		}
	}
	if sys != 2 {
		t.Fatalf("expire entries = %d", sys)
	}
}

func TestListPagingAndOwner(t *testing.T) {
	s, _, clk := setup(t, nil)
	ctx := context.Background()
	other := newProposal()
	other.Token.TokenID, other.Token.Name = 8, "made-up-other"
	for i := 0; i < 5; i++ {
		if _, err := s.Create(ctx, newProposal()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(ctx, other); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Second)
	}
	var seen int
	cursor := ""
	for {
		page, next, err := s.List(ctx, proposals.Filter{TokenID: 7, Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range page {
			if p.TokenID != 7 {
				t.Fatalf("foreign proposal %+v", p)
			}
		}
		seen += len(page)
		if next == "" {
			break
		}
		cursor = next
	}
	if seen != 5 {
		t.Fatalf("seen %d", seen)
	}
	if _, _, err := s.List(ctx, proposals.Filter{Cursor: "!!"}); !errors.Is(err, proposals.ErrCursor) {
		t.Fatalf("bad cursor = %v", err)
	}
	if _, _, err := s.List(ctx, proposals.Filter{Status: "made-up"}); !errors.Is(err, proposals.ErrInvalid) {
		t.Fatalf("bad status = %v", err)
	}
}

type noBudget struct{}

func (noBudget) CheckBudget(context.Context, bun.IDB, tokens.Principal) (int, error) {
	return 0, tokens.ErrBudgetExhausted
}

func TestCreateChecksBudgetAndInput(t *testing.T) {
	s, d, _ := setup(t, noBudget{})
	ctx := context.Background()
	if _, err := s.Create(ctx, newProposal()); !errors.Is(err, tokens.ErrBudgetExhausted) {
		t.Fatalf("budget = %v", err)
	}
	if len(entries(t, d)) != 0 {
		t.Fatal("entry written without a proposal")
	}
	s2, _, _ := setup(t, nil)
	bad := newProposal()
	bad.Payload = json.RawMessage(`{not json`)
	if _, err := s2.Create(ctx, bad); !errors.Is(err, proposals.ErrInvalid) {
		t.Fatalf("bad payload = %v", err)
	}
	api := newProposal()
	api.Token.Kind = tokens.KindAPI
	if _, err := s2.Create(ctx, api); !errors.Is(err, proposals.ErrInvalid) {
		t.Fatalf("api token = %v", err)
	}
	if _, err := s2.Reject(ctx, activity.AgentActor(7, "made-up-bot", "mcp", "full"), 1, ""); !errors.Is(err, proposals.ErrInvalid) {
		t.Fatalf("agent decider = %v", err)
	}
}
