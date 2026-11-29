package sqlitestore_test

import (
	"testing"
	"time"
)

// Resolve in next release: the next release seen for the project fills resolved_in_release_id; events of
// the old release keep the issue resolved, an event of the next release regresses it.
func TestResolveInNextRelease(t *testing.T) {
	h := newHarness(t, 0)
	h.batch(mkEvent(evOpt{n: 1, fn: "c", release: "1.0"}), mkEvent(evOpt{n: 2, fn: "d", release: "1.0"}))
	now := t0.UnixMilli()
	h.exec(`UPDATE issues SET status = 'resolved', resolution = 'in_next_release', resolved_at = ?`, now)

	// More events of the current release: nothing changes.
	h.clk.Advance(time.Minute)
	h.batch(mkEvent(evOpt{n: 3, fn: "c", release: "1.0"}))
	if n := h.int(`SELECT count(*) FROM issues WHERE status = 'resolved' AND resolved_in_release_id IS NULL`); n != 2 {
		t.Fatalf("waiting issues = %d", n)
	}

	// Release 2.0 appears through an unrelated issue's event: both issues get it, stay resolved.
	h.batch(mkEvent(evOpt{n: 4, fn: "other", release: "2.0"}))
	rel2 := h.int(`SELECT id FROM releases WHERE version = '2.0'`)
	if n := h.int(`SELECT count(*) FROM issues WHERE status = 'resolved' AND resolved_in_release_id = ?`, rel2); n != 2 {
		t.Fatalf("issues assigned to 2.0 = %d", n)
	}
	if n := h.int(`SELECT count(*) FROM activity_log WHERE action = 'issue.next_release' AND actor_type = 'system'
		AND json_extract(details, '$.release') = '2.0'`); n != 2 {
		t.Fatalf("next_release activity = %d", n)
	}

	// Old release events: still resolved. Next-release event: regression.
	h.batch(mkEvent(evOpt{n: 5, fn: "c", release: "1.0"}))
	if s := h.str(`SELECT status FROM issues WHERE culprit LIKE '% in c'`); s != "resolved" {
		t.Fatalf("c after an old-release event: %s", s)
	}
	h.batch(mkEvent(evOpt{n: 6, fn: "c", release: "2.0"}))
	if s := h.str(`SELECT status FROM issues WHERE culprit LIKE '% in c'`); s != "unresolved" {
		t.Fatalf("c after a next-release event: %s", s)
	}
	if s := h.str(`SELECT status FROM issues WHERE culprit LIKE '% in d'`); s != "resolved" {
		t.Fatalf("d: %s", s)
	}

	// A release first seen in the same batch as the issue's own event regresses it at once.
	h.exec(`UPDATE issues SET status = 'resolved', resolution = 'in_next_release', resolved_in_release_id = NULL,
		regressed_at = NULL, resolved_at = ? WHERE culprit LIKE '% in c'`, now)
	h.batch(mkEvent(evOpt{n: 7, fn: "c", release: "3.0"}))
	if s := h.str(`SELECT status FROM issues WHERE culprit LIKE '% in c'`); s != "unresolved" {
		t.Fatalf("c after an event in a brand-new release: %s", s)
	}
}
