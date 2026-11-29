package workflow_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
)

func TestResolveUnresolveAndActivity(t *testing.T) {
	e := newEnv(t)
	id := e.ingest(evOpt{})

	if ok, err := e.svc.Resolve(ctx(), alice, id, workflow.Resolution{Kind: workflow.ResolveNow}); err != nil || !ok {
		t.Fatalf("resolve: %v %v", ok, err)
	}
	if got := e.str(`SELECT status || '/' || resolution FROM issues WHERE id = ?`, id); got != "resolved/now" {
		t.Fatalf("state %s", got)
	}
	// Same resolution again: no change, no second entry.
	if ok, _ := e.svc.Resolve(ctx(), alice, id, workflow.Resolution{Kind: workflow.ResolveNow}); ok {
		t.Fatal("second resolve reported a change")
	}
	if n := e.acts("issue.resolve", id); n != 1 {
		t.Fatalf("resolve entries %d", n)
	}
	if got := e.str(`SELECT actor_type || '/' || actor_name || '/' || via FROM activity_log WHERE action = 'issue.resolve'`); got != "user/alice/ui" {
		t.Fatalf("actor %s", got)
	}

	// In release X creates the release and a newer release regresses it through the writer.
	if _, err := e.svc.Resolve(ctx(), bot, id, workflow.Resolution{Kind: workflow.ResolveInRelease, Release: "web@1.1.0"}); err != nil {
		t.Fatal(err)
	}
	if got := e.str(`SELECT i.resolution || '/' || r.version FROM issues i JOIN releases r ON r.id = i.resolved_in_release_id WHERE i.id = ?`, id); got != "in_release/web@1.1.0" {
		t.Fatalf("release resolution %s", got)
	}
	if got := e.str(`SELECT actor_type || '/' || trust_level FROM activity_log WHERE action = 'issue.resolve' ORDER BY id DESC LIMIT 1`); got != "agent/full" {
		t.Fatalf("agent actor %s", got)
	}
	if _, err := e.svc.Resolve(ctx(), alice, id, workflow.Resolution{Kind: workflow.ResolveInNextRelease}); err != nil {
		t.Fatal(err)
	}
	if got := e.str(`SELECT resolution FROM issues WHERE id = ?`, id); got != "in_next_release" {
		t.Fatal(got)
	}
	if _, err := e.svc.Resolve(ctx(), alice, id, workflow.Resolution{Kind: "bogus"}); !errors.Is(err, workflow.ErrInvalid) {
		t.Fatalf("bogus: %v", err)
	}
	if _, err := e.svc.Resolve(ctx(), alice, 999, workflow.Resolution{Kind: workflow.ResolveNow}); !errors.Is(err, workflow.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}

	if ok, err := e.svc.Unresolve(ctx(), alice, id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := e.str(`SELECT status || '/' || COALESCE(resolution, '-') FROM issues WHERE id = ?`, id); got != "unresolved/-" {
		t.Fatal(got)
	}
	if e.acts("issue.unresolve", id) != 1 {
		t.Fatal("unresolve entry")
	}
}

func TestIgnoreAndSnoozeInterplayWithWriter(t *testing.T) {
	e := newEnv(t)
	id := e.ingest(evOpt{user: "u1"})

	if _, err := e.svc.Ignore(ctx(), alice, id); err != nil {
		t.Fatal(err)
	}
	// Ignored forever: more events never bring it back.
	e.ingest(evOpt{user: "u2"})
	if got := e.str(`SELECT status FROM issues WHERE id = ?`, id); got != "ignored" {
		t.Fatalf("status %s", got)
	}

	// Snooze for 2 more events: 1 more keeps it ignored, the second un-snoozes (writer, actor ingest).
	if err := e.svc.Snooze(ctx(), alice, id, workflow.SnoozeSpec{Events: 2}); err != nil {
		t.Fatal(err)
	}
	if got := e.int(`SELECT ignore_until_times_seen - times_seen FROM issues WHERE id = ?`, id); got != 2 {
		t.Fatalf("target delta %d", got)
	}
	e.ingest(evOpt{user: "u1"})
	if got := e.str(`SELECT status FROM issues WHERE id = ?`, id); got != "ignored" {
		t.Fatalf("after 1 event: %s", got)
	}
	e.ingest(evOpt{user: "u1"})
	if got := e.str(`SELECT status FROM issues WHERE id = ?`, id); got != "unresolved" {
		t.Fatalf("after 2 events: %s", got)
	}
	if got := e.str(`SELECT actor_name || '/' || json_extract(details, '$.reason') FROM activity_log WHERE action = 'issue.unsnooze' AND target_id = ?`, id); got != "ingest/times_seen" {
		t.Fatalf("unsnooze entry %s", got)
	}

	// Snooze until N more users: events from known users do not count, a new user does.
	if err := e.svc.Snooze(ctx(), alice, id, workflow.SnoozeSpec{Users: 1}); err != nil {
		t.Fatal(err)
	}
	e.ingest(evOpt{user: "u1"})
	if got := e.str(`SELECT status FROM issues WHERE id = ?`, id); got != "ignored" {
		t.Fatalf("known user: %s", got)
	}
	e.ingest(evOpt{user: "u3"})
	if got := e.str(`SELECT json_extract(details, '$.reason') FROM activity_log WHERE action = 'issue.unsnooze' ORDER BY id DESC LIMIT 1`); got != "user_count" {
		t.Fatalf("reason %s", got)
	}

	// Validation.
	if err := e.svc.Snooze(ctx(), alice, id, workflow.SnoozeSpec{}); !errors.Is(err, workflow.ErrInvalid) {
		t.Fatalf("empty snooze: %v", err)
	}
	if err := e.svc.Snooze(ctx(), alice, id, workflow.SnoozeSpec{Until: t0.Add(-time.Hour)}); !errors.Is(err, workflow.ErrInvalid) {
		t.Fatalf("past snooze: %v", err)
	}
}

func TestSnoozeUntilTimeExpiresByJobAndWriter(t *testing.T) {
	e := newEnv(t)
	pub := &pubRec{}
	svc := workflow.New(e.d, e.clk, workflow.Deps{Cache: e.store, Publisher: pub})
	a := e.ingest(evOpt{})
	b := e.ingest(evOpt{fn: "other"})
	for _, id := range []int64{a, b} {
		if err := svc.Snooze(ctx(), alice, id, workflow.SnoozeSpec{Until: t0.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := svc.ExpireSnoozes(ctx()); err != nil || n != 0 {
		t.Fatalf("early expiry %d %v", n, err)
	}
	e.clk.Advance(2 * time.Hour)
	// Issue a: the writer un-snoozes it when an event arrives after the time.
	e.ingest(evOpt{at: e.clk.Now()})
	if got := e.str(`SELECT status FROM issues WHERE id = ?`, a); got != "unresolved" {
		t.Fatalf("writer unsnooze: %s", got)
	}
	// Issue b: no event; the job does it.
	if n, err := svc.ExpireSnoozes(ctx()); err != nil || n != 1 {
		t.Fatalf("expiry %d %v", n, err)
	}
	if got := e.str(`SELECT status || '/' || COALESCE(ignore_until, '-') FROM issues WHERE id = ?`, b); got != "unresolved/-" {
		t.Fatal(got)
	}
	if got := e.str(`SELECT actor_type || '/' || actor_name FROM activity_log WHERE action = 'issue.unsnooze' AND target_id = ?`, b); got != "system/snooze-expiry" {
		t.Fatal(got)
	}
	if len(pub.evs) != 1 {
		t.Fatalf("published %d", len(pub.evs))
	}
}

func TestDiscardFutureAndAgentRules(t *testing.T) {
	e := newEnv(t)
	id := e.ingest(evOpt{})
	if workflow.CanDiscard(bot) || workflow.CanDelete(bot) || !workflow.CanDiscard(alice) {
		t.Fatal("agent checks")
	}
	if _, err := e.svc.DiscardFuture(ctx(), bot, id); !errors.Is(err, workflow.ErrAgentForbidden) {
		t.Fatalf("agent discard: %v", err)
	}
	if err := e.svc.DeleteIssue(ctx(), bot, id); !errors.Is(err, workflow.ErrAgentForbidden) {
		t.Fatalf("agent delete: %v", err)
	}
	e.exec(`UPDATE projects SET inbound_filters = '{"web_crawlers":true}' WHERE id = 1`)
	if ok, err := e.svc.DiscardFuture(ctx(), alice, id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	hash := e.str(`SELECT lower(hex(hash)) FROM issue_fingerprints WHERE issue_id = ?`, id)
	if got := e.str(`SELECT json_extract(inbound_filters, '$.discarded_hashes[0]') FROM projects WHERE id = 1`); got != hash {
		t.Fatalf("hash %s want %s", got, hash)
	}
	if st := e.str(`SELECT status FROM issues WHERE id = ?`, id); st != "ignored" {
		t.Fatalf("discard must also ignore the issue, status %s", st)
	}
	if e.int(`SELECT json_extract(inbound_filters, '$.web_crawlers') FROM projects WHERE id = 1`) != 1 {
		t.Fatal("other filter settings lost")
	}
	if len(e.inv.projects) != 1 || e.inv.projects[0] != 1 {
		t.Fatalf("project invalidations %v", e.inv.projects)
	}
	if ok, _ := e.svc.DiscardFuture(ctx(), alice, id); ok {
		t.Fatal("second discard reported a change")
	}
	if e.acts("issue.discard", id) != 1 {
		t.Fatal("discard entries")
	}
	if ok, err := e.svc.StopDiscarding(ctx(), alice, id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if e.int(`SELECT COALESCE(json_array_length(inbound_filters, '$.discarded_hashes'), 0) FROM projects WHERE id = 1`) != 0 {
		t.Fatal("hash still listed")
	}
}

func TestMergeMovesEverything(t *testing.T) {
	e := newEnv(t)
	base := t0.Add(-48 * time.Hour)
	// Target: one user, tag A. Source: two users (one shared), tag A and B, earlier first_seen.
	target := e.ingest(evOpt{user: "shared", at: t0, tags: map[string]string{"browser": "Chrome"}})
	src := e.ingestMany([]evOpt{
		{fn: "other", user: "shared", at: base, tags: map[string]string{"browser": "Chrome", "os": "mac"}},
		{fn: "other", user: "solo", at: base.Add(time.Hour), tags: map[string]string{"browser": "Firefox"}},
		{fn: "other", at: base.Add(2 * time.Hour)},
	})[0]
	if target == src {
		t.Fatal("same issue")
	}
	srcShort := e.int(`SELECT short_id FROM issues WHERE id = ?`, src)
	e.ingest(evOpt{fn: "third"}) // an unrelated issue stays
	e.exec(`INSERT INTO issue_watchers (issue_id, user_id, created_at) VALUES (?, 1, 1), (?, 2, 1), (?, 1, 1)`, src, src, target)
	if _, err := e.svc.AddComment(ctx(), alice, src, "seen on mobile too"); err != nil {
		t.Fatal(err)
	}
	wantTimes := e.int(`SELECT times_seen FROM issues WHERE id = ?`, target) + e.int(`SELECT times_seen FROM issues WHERE id = ?`, src)
	srcHash := e.str(`SELECT hex(hash) FROM issue_fingerprints WHERE issue_id = ?`, src)

	// Chunk size 2 forces several chunks for the 3 source events.
	svc := workflow.New(e.d, e.clk, workflow.Deps{Cache: e.store, ChunkSize: 2})
	if _, err := svc.Merge(ctx(), alice, target, []int64{target}); !errors.Is(err, workflow.ErrInvalid) {
		t.Fatalf("self merge: %v", err)
	}
	other := e.ingest(evOpt{project: 2})
	if _, err := svc.Merge(ctx(), alice, target, []int64{other}); !errors.Is(err, workflow.ErrConflict) {
		t.Fatalf("cross-project merge: %v", err)
	}
	res, err := svc.Merge(ctx(), alice, target, []int64{src})
	if err != nil || len(res.Merged) != 1 {
		t.Fatal(res, err)
	}

	if e.int(`SELECT count(*) FROM issues WHERE id = ?`, src) != 0 {
		t.Fatal("source issue still there")
	}
	if got := e.int(`SELECT times_seen FROM issues WHERE id = ?`, target); got != wantTimes {
		t.Fatalf("times_seen %d want %d", got, wantTimes)
	}
	if got := e.int(`SELECT count(*) FROM events WHERE issue_id = ?`, target); got != wantTimes {
		t.Fatalf("events %d want %d", got, wantTimes)
	}
	if got := e.int(`SELECT user_count FROM issues WHERE id = ?`, target); got != 2 {
		t.Fatalf("user_count %d (shared counted once)", got)
	}
	if got := e.int(`SELECT count(*) FROM issue_users WHERE issue_id = ?`, target); got != 2 {
		t.Fatal("issue_users", got)
	}
	if got := e.int(`SELECT first_seen FROM issues WHERE id = ?`, target); got != base.UnixMilli() {
		t.Fatalf("first_seen %d", got)
	}
	if got := e.int(`SELECT issue_id FROM issue_redirects WHERE project_id = 1 AND short_id = ?`, srcShort); got != target {
		t.Fatalf("redirect → %d", got)
	}
	if got := e.int(`SELECT issue_id FROM issue_fingerprints WHERE hex(hash) = ?`, srcHash); got != target {
		t.Fatal("fingerprint not moved")
	}
	if got := e.int(`SELECT times_seen FROM issue_tag_values WHERE issue_id = ? AND key = 'browser' AND value = 'Chrome'`, target); got != 2 {
		t.Fatalf("Chrome count %d", got)
	}
	if got := e.int(`SELECT values_seen FROM issue_tag_keys WHERE issue_id = ? AND key = 'browser'`, target); got != 2 {
		t.Fatalf("browser values_seen %d", got)
	}
	if e.int(`SELECT count(*) FROM issue_tag_keys WHERE issue_id = ? AND key = 'os'`, target) != 1 {
		t.Fatal("os tag not folded")
	}
	if got := e.int(`SELECT sum(times_seen) FROM issue_hourly_counts WHERE issue_id = ?`, target); got != wantTimes {
		t.Fatalf("hourly %d", got)
	}
	if got := e.int(`SELECT count(*) FROM issue_watchers WHERE issue_id = ?`, target); got != 2 {
		t.Fatalf("watchers %d", got)
	}
	if got := e.int(`SELECT count(*) FROM issue_comments WHERE issue_id = ?`, target); got != 1 {
		t.Fatal("comment not moved")
	}
	if e.acts("issue.merge", target) != 1 {
		t.Fatal("merge entry")
	}
	if got := e.str(`SELECT json_extract(details, '$.source_issue_id') || '/' || json_extract(details, '$.events_moved') FROM activity_log WHERE action = 'issue.merge'`); got != "2/3" {
		t.Fatal(got)
	}

	// A later event with the source's grouping lands in the target (cache invalidated).
	ids := e.ingestMany([]evOpt{{fn: "other", user: "late"}})
	if ids[0] != target {
		t.Fatalf("late event went to issue %d, want %d", ids[0], target)
	}
	if got := e.int(`SELECT user_count FROM issues WHERE id = ?`, target); got != 3 {
		t.Fatalf("user_count after late event %d", got)
	}
}

func TestBulkAssignResolveIgnoreAndDelete(t *testing.T) {
	e := newEnv(t)
	ids := e.ingestMany([]evOpt{{fn: "a"}, {fn: "b"}, {fn: "c"}})

	r, err := e.svc.BulkAssign(ctx(), alice, ids, 7)
	if err != nil || len(r.Changed) != 3 {
		t.Fatal(r, err)
	}
	r, _ = e.svc.BulkAssign(ctx(), alice, ids, 7)
	if len(r.Skipped) != 3 {
		t.Fatalf("re-assign %+v", r)
	}
	if e.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.assign'`) != 3 {
		t.Fatal("assign entries")
	}
	if ok, err := e.svc.Unassign(ctx(), bob, ids[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if e.int(`SELECT assignee_user_id IS NULL FROM issues WHERE id = ?`, ids[0]) != 1 {
		t.Fatal("not unassigned")
	}
	if e.acts("issue.unassign", ids[0]) != 1 {
		t.Fatal("unassign entry")
	}

	if _, err := e.svc.BulkResolve(ctx(), alice, ids, workflow.Resolution{Kind: workflow.ResolveNow}); err != nil {
		t.Fatal(err)
	}
	if e.int(`SELECT count(*) FROM issues WHERE status = 'resolved'`) != 3 || e.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.resolve'`) != 3 {
		t.Fatal("bulk resolve")
	}
	// A missing id rolls the whole bulk back.
	if _, err := e.svc.BulkIgnore(ctx(), alice, []int64{ids[0], 12345}); !errors.Is(err, workflow.ErrNotFound) {
		t.Fatal(err)
	}
	if e.int(`SELECT count(*) FROM issues WHERE status = 'ignored'`) != 0 {
		t.Fatal("partial bulk applied")
	}
	if _, err := e.svc.BulkIgnore(ctx(), alice, ids[:2]); err != nil {
		t.Fatal(err)
	}
	if e.int(`SELECT count(*) FROM issues WHERE status = 'ignored'`) != 2 {
		t.Fatal("bulk ignore")
	}

	// Delete in chunks of 2 events; cache invalidated so a new event recreates the issue.
	svc := workflow.New(e.d, e.clk, workflow.Deps{Cache: e.store, ChunkSize: 2})
	for i := 0; i < 4; i++ {
		e.ingest(evOpt{fn: "a"})
	}
	if err := svc.DeleteIssue(ctx(), alice, ids[0]); err != nil {
		t.Fatal(err)
	}
	if e.int(`SELECT count(*) FROM issues WHERE id = ?`, ids[0]) != 0 || e.int(`SELECT count(*) FROM events WHERE issue_id = ?`, ids[0]) != 0 {
		t.Fatal("not deleted")
	}
	if e.acts("issue.delete", ids[0]) != 1 {
		t.Fatal("delete entry")
	}
	if got := e.ingest(evOpt{fn: "a"}); got == ids[0] {
		t.Fatal("event went to a deleted issue")
	}
}

func TestCommentsAndWatchers(t *testing.T) {
	e := newEnv(t)
	id := e.ingest(evOpt{})
	c, err := e.svc.AddComment(ctx(), alice, id, "  looking into it  ")
	if err != nil || c.Body != "looking into it" {
		t.Fatal(c, err)
	}
	if _, err := e.svc.AddComment(ctx(), alice, id, "   "); !errors.Is(err, workflow.ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := e.svc.AddComment(ctx(), alice, 999, "x"); !errors.Is(err, workflow.ErrNotFound) {
		t.Fatalf("missing issue: %v", err)
	}
	bc, err := e.svc.AddComment(ctx(), bot, id, "root cause: nil sku")
	if err != nil {
		t.Fatal(err)
	}
	// Own only.
	if err := e.svc.EditComment(ctx(), bob, c.ID, "hijack"); !errors.Is(err, workflow.ErrForbidden) {
		t.Fatalf("edit other: %v", err)
	}
	if err := e.svc.DeleteComment(ctx(), alice, bc.ID); !errors.Is(err, workflow.ErrForbidden) {
		t.Fatalf("delete other: %v", err)
	}
	if err := e.svc.EditComment(ctx(), alice, c.ID, "fixed in #12"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteComment(ctx(), bot, bc.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteComment(ctx(), bot, bc.ID); !errors.Is(err, workflow.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	list, err := e.svc.ListComments(ctx(), id)
	if err != nil || len(list) != 1 || list[0].Body != "fixed in #12" || list[0].EditedAt == nil {
		t.Fatal(list, err)
	}
	if e.int(`SELECT count(*) FROM issue_comments WHERE issue_id = ? AND deleted_at IS NOT NULL`, id) != 1 {
		t.Fatal("not a soft delete")
	}
	for _, a := range []string{"issue.comment", "issue.comment_edit", "issue.comment_delete"} {
		if e.acts(a, id) == 0 {
			t.Fatalf("no %s entry", a)
		}
	}
	// The activity entry never carries the body.
	if e.int(`SELECT count(*) FROM activity_log WHERE details LIKE '%nil sku%' OR details LIKE '%looking into%'`) != 0 {
		t.Fatal("comment text in activity")
	}

	// Watchers: people only, idempotent.
	if ok, err := e.svc.Watch(ctx(), alice, id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _ := e.svc.Watch(ctx(), alice, id); ok {
		t.Fatal("double watch")
	}
	if _, err := e.svc.Watch(ctx(), bot, id); !errors.Is(err, workflow.ErrForbidden) {
		t.Fatalf("agent watch: %v", err)
	}
	if _, err := e.svc.Watch(ctx(), bob, id); err != nil {
		t.Fatal(err)
	}
	w, _ := e.svc.Watchers(ctx(), id)
	if len(w) != 2 || w[0] != 1 || w[1] != 2 {
		t.Fatal(w)
	}
	if ok, err := e.svc.Unwatch(ctx(), alice, id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _ := e.svc.Unwatch(ctx(), alice, id); ok {
		t.Fatal("double unwatch")
	}
	if e.acts("issue.watch", id) != 2 || e.acts("issue.unwatch", id) != 1 {
		t.Fatal("watch entries")
	}
}
