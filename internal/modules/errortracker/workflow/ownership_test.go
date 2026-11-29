package workflow_test

import (
	"context"
	"errors"
	"testing"
	"time"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/platform/eventbus"
)

func TestOwnershipRulesAndAssigner(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.AddOwnershipRule(ctx(), alice, 1, "path", "billing/*", 11); err != nil {
		t.Fatal(err)
	}
	r2, err := e.svc.AddOwnershipRule(ctx(), alice, 1, "url", "https://shop.example.com/checkout*", 12)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddOwnershipRule(ctx(), alice, 1, "path", "shop/*", 13); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddOwnershipRule(ctx(), alice, 1, "regex", "x", 1); !errors.Is(err, workflow.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := e.svc.AddOwnershipRule(ctx(), alice, 77, "path", "x", 1); !errors.Is(err, workflow.ErrNotFound) {
		t.Fatal(err)
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'ownership.create'`) != 3 {
		t.Fatal("create entries")
	}

	bus := eventbus.NewMemory(slogDiscard(), 16)
	defer bus.Close(ctx())
	assigner := workflow.NewOwnershipAssigner(e.d, e.clk, nil, nil)
	cancel := assigner.Subscribe(bus)
	defer cancel()

	// Path rule 1 (first match wins even though shop/* also matches).
	a := e.ingest(evOpt{file: "billing/invoice.py", fn: "a"})
	// URL rule.
	b := e.ingest(evOpt{file: "other/x.py", fn: "b", url: "https://SHOP.example.com/checkout/pay?x=1"})
	// Falls to the third rule by path.
	c := e.ingest(evOpt{fn: "c"})
	// No rule.
	d := e.ingest(evOpt{file: "lib/util.py", fn: "d"})
	// Other project: its issue is untouched.
	f := e.ingest(evOpt{project: 2, file: "billing/invoice.py", fn: "f"})

	var created []et.IssueCreated
	for _, id := range []int64{a, b, c, d, f} {
		var ic et.IssueCreated
		ic.IssueID = id
		ic.ProjectID = e.int(`SELECT project_id FROM issues WHERE id = ?`, id)
		ic.EventID = e.str(`SELECT lower(hex(event_id)) FROM events WHERE issue_id = ? LIMIT 1`, id)
		created = append(created, ic)
	}
	if err := bus.Publish(ctx(), toEvents(created)...); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return e.int(`SELECT count(*) FROM activity_log WHERE actor_name = 'ownership'`) == 3 })

	want := map[int64]int64{a: 11, b: 12, c: 13}
	for id, user := range want {
		if got := e.int(`SELECT COALESCE(assignee_user_id, 0) FROM issues WHERE id = ?`, id); got != user {
			t.Errorf("issue %d assignee %d want %d", id, got, user)
		}
		if got := e.str(`SELECT actor_type || '/' || actor_name FROM activity_log WHERE action = 'issue.assign' AND target_id = ?`, id); got != "system/ownership" {
			t.Errorf("actor %s", got)
		}
	}
	for _, id := range []int64{d, f} {
		if e.int(`SELECT assignee_user_id IS NULL FROM issues WHERE id = ?`, id) != 1 {
			t.Errorf("issue %d should be unassigned", id)
		}
	}

	// An issue someone already assigned is left alone.
	g := e.ingest(evOpt{file: "billing/late.py", fn: "g"})
	if _, err := e.svc.Assign(ctx(), bob, g, 99); err != nil {
		t.Fatal(err)
	}
	if n, err := assigner.Assign(ctx(), et.IssueCreated{IssueID: g, ProjectID: 1, EventID: e.str(`SELECT lower(hex(event_id)) FROM events WHERE issue_id = ?`, g)}); err != nil || n != 0 {
		t.Fatalf("overwrote assignee: %d %v", n, err)
	}

	// Update / delete rules.
	pat := "https://shop.example.com/cart*"
	if _, err := e.svc.UpdateOwnershipRule(ctx(), bob, r2.ID, workflow.RuleUpdate{Pattern: &pat}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteOwnershipRule(ctx(), bob, r2.ID); err != nil {
		t.Fatal(err)
	}
	rules, _ := e.svc.ListOwnershipRules(ctx(), 1)
	if len(rules) != 2 {
		t.Fatalf("%d rules", len(rules))
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action IN ('ownership.update', 'ownership.delete')`) != 2 {
		t.Fatal("update/delete entries")
	}
}

func TestMatchRuleGlobs(t *testing.T) {
	rules := []workflow.OwnershipRule{
		{ID: 1, Kind: "path", Pattern: "src/*/db?.go", AssigneeUserID: 1},
		{ID: 2, Kind: "url", Pattern: "*/api/v?/orders*", AssigneeUserID: 2},
	}
	cases := []struct {
		f    workflow.IssueFacts
		want int64
	}{
		{workflow.IssueFacts{Paths: []string{"src/store/db1.go"}}, 1},
		{workflow.IssueFacts{Paths: []string{"src/store/db12.go"}}, 0},
		{workflow.IssueFacts{Paths: []string{"x"}, URL: "https://h/API/v2/orders/9"}, 2},
		{workflow.IssueFacts{URL: "https://h/api/orders"}, 0},
	}
	for _, c := range cases {
		r, ok := workflow.MatchRule(rules, c.f)
		if c.want == 0 && ok || c.want != 0 && (!ok || r.ID != c.want) {
			t.Errorf("%+v → %v %v, want %d", c.f, r, ok, c.want)
		}
	}
}

func toEvents(in []et.IssueCreated) []eventbus.Event {
	out := make([]eventbus.Event, len(in))
	for i, c := range in {
		out[i] = c
	}
	return out
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

var _ = context.Background
