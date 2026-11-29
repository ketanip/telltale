package ops

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var ctx = context.Background()

// setup returns a migrated DB with project 1 and key 1.
func setup(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	err = d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('p', 'P', 0, 0)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO project_keys (project_id, public_key, created_at, updated_at) VALUES (1, '0123456789abcdef0123456789abcdef', 0, 0)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func quantity(t *testing.T, d *db.DB, where string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := d.Read().QueryRowContext(ctx, `SELECT coalesce(sum(quantity), 0) FROM ingest_outcomes WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func batch(received time.Time, kinds ...ingest.OutcomeKind) ingest.OutcomeBatch {
	b := ingest.OutcomeBatch{ProjectID: 1, KeyID: 1, Received: received, Status: 200}
	for i, k := range kinds {
		b.Outcomes = append(b.Outcomes, ingest.Outcome{ItemIndex: i, ItemType: "event", Category: ingest.CategoryError, Kind: k})
	}
	return b
}

func TestAggregatesAndFlushes(t *testing.T) {
	d := setup(t)
	r := NewOutcomeRecorder(d, RecorderOptions{FlushInterval: time.Hour})
	h1 := time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)
	h2 := h1.Add(time.Hour)
	r.RecordOutcomes(ctx, batch(h1, ingest.OutcomeKept, ingest.OutcomeKept, ingest.OutcomeFiltered))
	r.RecordOutcomes(ctx, batch(h1.Add(20*time.Minute), ingest.OutcomeKept))
	r.RecordOutcomes(ctx, batch(h2, ingest.OutcomeKept))
	rl := batch(h1, ingest.OutcomeRateLimited)
	rl.Outcomes[0].Reason = ingest.ReasonKeyQuota
	r.RecordOutcomes(ctx, rl)
	r.RecordOutcomes(ctx, batch(h1, "bogus")) // unknown kind is ignored

	if quantity(t, d, "1=1") != 0 {
		t.Fatal("nothing should be written before the flush")
	}
	if err := r.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	b1 := h1.Truncate(time.Hour).UnixMilli()
	if got := quantity(t, d, "bucket_start = ? AND outcome = 'kept'", b1); got != 3 {
		t.Errorf("kept in hour 1 = %d, want 3", got)
	}
	if got := quantity(t, d, "outcome = 'kept' AND bucket_start = ?", h2.Truncate(time.Hour).UnixMilli()); got != 1 {
		t.Errorf("kept in hour 2 = %d", got)
	}
	if got := quantity(t, d, "outcome = 'rate_limited' AND reason = 'key_quota'"); got != 1 {
		t.Errorf("rate_limited = %d", got)
	}
	var rows int
	_ = d.Read().QueryRowContext(ctx, `SELECT count(*) FROM ingest_outcomes`).Scan(&rows)
	if rows != 4 {
		t.Errorf("rows = %d, want 4 (kept h1, filtered h1, kept h2, rate_limited h1)", rows)
	}

	// A second flush adds to the existing rows (upsert).
	r.RecordOutcomes(ctx, batch(h1, ingest.OutcomeKept))
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := quantity(t, d, "bucket_start = ? AND outcome = 'kept'", b1); got != 4 {
		t.Errorf("kept after Close = %d, want 4", got)
	}
	if err := r.Close(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
}

func TestTimerFlush(t *testing.T) {
	d := setup(t)
	r := NewOutcomeRecorder(d, RecorderOptions{FlushInterval: 20 * time.Millisecond})
	defer r.Close(ctx)
	r.RecordOutcomes(ctx, batch(time.Now(), ingest.OutcomeKept))
	deadline := time.Now().Add(3 * time.Second)
	for quantity(t, d, "1=1") != 1 {
		if time.Now().After(deadline) {
			t.Fatal("timer flush did not happen")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFullQueueDropsWithoutBlocking(t *testing.T) {
	d := setup(t)
	r := &OutcomeRecorder{db: d, log: slog.New(slog.NewTextHandler(io.Discard, nil)), ch: make(chan ingest.OutcomeBatch, 1)} // no consumer
	r.RecordOutcomes(ctx, batch(time.Now(), ingest.OutcomeKept))
	done := make(chan struct{})
	go func() {
		r.RecordOutcomes(ctx, batch(time.Now(), ingest.OutcomeKept))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RecordOutcomes blocked on a full queue")
	}
	if r.Dropped() != 1 {
		t.Fatalf("dropped = %d", r.Dropped())
	}
}

func TestRecordAfterCloseCountsDropped(t *testing.T) {
	d := setup(t)
	r := NewOutcomeRecorder(d, RecorderOptions{})
	_ = r.Close(ctx)
	r.RecordOutcomes(ctx, batch(time.Now(), ingest.OutcomeKept)) // must not panic
	if r.Dropped() != 1 {
		t.Fatalf("dropped = %d", r.Dropped())
	}
}

func TestBadRowDoesNotLoseOthers(t *testing.T) {
	d := setup(t)
	r := NewOutcomeRecorder(d, RecorderOptions{FlushInterval: time.Hour})
	bad := batch(time.Now(), ingest.OutcomeKept)
	bad.ProjectID = 99 // violates the foreign key
	r.RecordOutcomes(ctx, bad)
	r.RecordOutcomes(ctx, batch(time.Now(), ingest.OutcomeKept))
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := quantity(t, d, "project_id = 1"); got != 1 {
		t.Errorf("good row quantity = %d, want 1", got)
	}
	if r.FlushErrors() != 1 {
		t.Errorf("flush errors = %d", r.FlushErrors())
	}
}
