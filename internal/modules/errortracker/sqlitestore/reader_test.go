package sqlitestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/modules/ingest"

	et "github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"
	"github.com/ketanip/telltale/internal/platform/db"
)

func TestReaderIssuesAndEvents(t *testing.T) {
	h := newHarness(t, 0)
	ctx := context.Background()
	var units []ingest.WorkUnit
	for n := range 3 {
		units = append(units, mkEvent(evOpt{n: n, release: "1.0.0", environment: "production", at: t0.Add(time.Duration(n) * time.Minute)}))
	}
	h.batch(units...)
	h.batch(mkEvent(evOpt{n: 10, typ: "ValueError", at: t0})) // a second issue, WEB-SHOP-2

	r, err := et.ReaderDrivers.Open(db.Engine, et.ReaderConfig{DB: h.d})
	if err != nil {
		t.Fatal(err)
	}
	iss, redirected, err := r.IssueByShortID(ctx, "web-shop", 1)
	if err != nil || redirected {
		t.Fatalf("by short id: %+v %v %v", iss, redirected, err)
	}
	if iss.ShortName() != "WEB-SHOP-1" || iss.TimesSeen != 3 || iss.Status != "unresolved" || iss.FirstRelease != "1.0.0" {
		t.Fatalf("issue = %+v", iss)
	}
	var meta map[string]any
	if err := json.Unmarshal(iss.Metadata, &meta); err != nil {
		t.Fatalf("metadata %s: %v", iss.Metadata, err)
	}
	if got, err := r.Issue(ctx, iss.ID); err != nil || got.ID != iss.ID {
		t.Fatalf("by id: %+v %v", got, err)
	}
	if _, err := r.Issue(ctx, 9999); !errors.Is(err, et.ErrNotFound) {
		t.Fatalf("missing issue err = %v", err)
	}

	// Paging, newest first, one per page.
	var seen []string
	cursor := ""
	for range 5 {
		page, err := r.Events(ctx, iss.ID, 1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Events {
			seen = append(seen, e.EventID)
			if e.Release != "1.0.0" || e.Environment != "production" || !e.Handled {
				t.Fatalf("event = %+v", e)
			}
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	want := []string{eventID(2), eventID(1), eventID(0)}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("pages = %v, want %v", seen, want)
	}
	if _, err := r.Events(ctx, iss.ID, 1, "!!"); !errors.Is(err, et.ErrInvalidCursor) {
		t.Fatalf("bad cursor err = %v", err)
	}

	latest, err := r.LatestEvent(ctx, iss.ID)
	if err != nil || latest.EventID != eventID(2) {
		t.Fatalf("latest = %+v %v", latest.EventSummary, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(latest.Payload, &payload); err != nil || payload["event_id"] != eventID(2) {
		t.Fatalf("payload %s: %v", latest.Payload, err)
	}
	ev, err := r.Event(ctx, iss.ID, strings.ToUpper(eventID(1)))
	if err != nil || ev.EventID != eventID(1) {
		t.Fatalf("event = %+v %v", ev.EventSummary, err)
	}
	// An event of another issue is not found through this issue.
	if _, err := r.Event(ctx, iss.ID, eventID(10)); !errors.Is(err, et.ErrNotFound) {
		t.Fatalf("foreign event err = %v", err)
	}

	// A merged short id redirects to its target.
	h.exec(`INSERT INTO issue_redirects (project_id, short_id, issue_id, created_at) VALUES (1, 77, ?, 0)`, iss.ID)
	got, redirected, err := r.IssueByShortID(ctx, "web-shop", 77)
	if err != nil || !redirected || got.ID != iss.ID {
		t.Fatalf("redirect: %+v %v %v", got, redirected, err)
	}
	if _, _, err := r.IssueByShortID(ctx, "web-shop", 78); !errors.Is(err, et.ErrNotFound) {
		t.Fatalf("unknown short id err = %v", err)
	}

	stats, err := r.ProjectStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := stats[1]; s.Unresolved != 2 || s.LastSeen == nil || !s.LastSeen.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("stats = %+v", stats)
	}
	if _, ok := stats[2]; ok {
		t.Fatalf("project without issues has stats: %+v", stats)
	}
}

// TestReaderQueryPlans checks the event list and the latest event read events_issue_occurred in order
// (no table scan, no sort step).
func TestReaderQueryPlans(t *testing.T) {
	d := newDB(t)
	ctx := context.Background()
	_ = sqlitestore.NewReader(d)
	for _, q := range []string{
		`SELECT e.id FROM events AS e WHERE e.issue_id = 1 AND (e.occurred_at, e.id) < (5, 5) ORDER BY e.occurred_at DESC, e.id DESC LIMIT 2`,
		`SELECT e.id FROM events AS e WHERE e.issue_id = 1 ORDER BY e.occurred_at DESC, e.id DESC LIMIT 1`,
	} {
		rows, err := d.Read().QueryContext(ctx, `EXPLAIN QUERY PLAN `+q)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		p := strings.Join(plan, " | ")
		if !strings.Contains(p, "events_issue_occurred") || strings.Contains(p, "TEMP B-TREE") || strings.Contains(p, "SCAN e") {
			t.Fatalf("plan for %s: %s", q, p)
		}
	}
}
