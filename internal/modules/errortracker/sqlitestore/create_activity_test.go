package sqlitestore_test

import (
	"testing"
	"time"
)

// 4.8: new issues get one issue.create activity row (actor system "ingest") in the batch transaction.
func TestNewIssuesWriteCreateActivity(t *testing.T) {
	h := newHarness(t, 0)
	h.batch(
		mkEvent(evOpt{n: 1}),
		mkEvent(evOpt{n: 2}),               // same issue
		mkEvent(evOpt{n: 3, fn: "remove"}), // second issue
		mkEvent(evOpt{n: 4, project: 2}),   // third, other project
		mkEvent(evOpt{n: 5, fn: "remove_two"}),
	)
	if got := h.int(`SELECT count(*) FROM issues`); got != 4 {
		t.Fatalf("issues %d", got)
	}
	if got := h.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.create' AND actor_type = 'system'
		AND actor_name = 'ingest' AND target_type = 'issue' AND target_id IN (SELECT id FROM issues) AND project_id IS NOT NULL`); got != 4 {
		t.Fatalf("issue.create rows %d", got)
	}
	if got := h.str(`SELECT json_extract(details, '$.short_id') || '/' || json_extract(details, '$.level') FROM activity_log
		WHERE action = 'issue.create' AND project_id = 2`); got != "1/error" {
		t.Fatalf("details %s", got)
	}
	// Existing issues do not write another row.
	h.clk.Advance(time.Minute)
	h.batch(mkEvent(evOpt{n: 6}))
	if got := h.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.create'`); got != 4 {
		t.Fatalf("rows after more events %d", got)
	}
}

// A merge or delete only needs Invalidate from any goroutine: the next batch rebuilds the cache.
func TestInvalidateAppliesOnNextBatch(t *testing.T) {
	h := newHarness(t, 0)
	h.batch(mkEvent(evOpt{n: 1}))
	h.exec(`DELETE FROM issues`)
	h.store.Invalidate()
	h.batch(mkEvent(evOpt{n: 2}))
	if got := h.int(`SELECT count(*) FROM issues`); got != 1 {
		t.Fatalf("issues %d", got)
	}
}
