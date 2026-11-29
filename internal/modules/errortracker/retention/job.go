package retention

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

// ActorName is the activity actor of the retention job (system, D18).
const ActorName = "retention"

// Defaults.
const (
	DefaultChunk           = 1000
	DefaultVacuumPages     = 10000
	DefaultHourlyRetention = 90 * 24 * time.Hour
)

// Options tune a Job. Zero values take the defaults.
type Options struct {
	// ChunkSize is the events deleted per transaction.
	ChunkSize int
	// VacuumPages is the most freelist pages handed back per run (PRAGMA incremental_vacuum(N)).
	VacuumPages int
	// HourlyRetention is how long issue_hourly_counts are kept (graph window); negative = keep forever.
	HourlyRetention time.Duration
	Logger          *slog.Logger
}

// Job is the event retention job. RunOnce is safe to call from several goroutines (calls serialise).
type Job struct {
	db    *db.DB
	clock clock.Clock
	opt   Options
	log   *slog.Logger
	mu    sync.Mutex
}

// New returns a Job.
func New(d *db.DB, clk clock.Clock, opt Options) *Job {
	if clk == nil {
		clk = clock.System{}
	}
	if opt.ChunkSize <= 0 {
		opt.ChunkSize = DefaultChunk
	}
	if opt.VacuumPages <= 0 {
		opt.VacuumPages = DefaultVacuumPages
	}
	if opt.HourlyRetention == 0 {
		opt.HourlyRetention = DefaultHourlyRetention
	}
	j := &Job{db: d, clock: clk, opt: opt, log: opt.Logger}
	if j.log == nil {
		j.log = slog.Default()
	}
	return j
}

// Result is what one run did.
type Result struct {
	EventsDeleted   int64
	PerProject      map[int64]int64 // project id → events deleted (only projects with deletions)
	HourlyDeleted   int64
	ActivityDeleted int64
	VacuumPages     int64 // freelist pages before the vacuum that were handed back (up to VacuumPages)
	Duration        time.Duration
}

// RunOnce runs the job once and records one activity entry (actor system "retention").
func (j *Job) RunOnce(ctx context.Context) (Result, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	start := time.Now()
	res := Result{PerProject: map[int64]int64{}}
	now := j.clock.Now()

	type proj struct {
		id   int64
		days int64
	}
	rows, err := j.db.Read().QueryContext(ctx, `SELECT p.id, COALESCE(p.retention_days, o.event_retention_days)
		FROM projects p, organisation o ORDER BY p.id`)
	if err != nil {
		return res, err
	}
	var projects []proj
	for rows.Next() {
		var p proj
		if err := rows.Scan(&p.id, &p.days); err != nil {
			_ = rows.Close()
			return res, err
		}
		projects = append(projects, p)
	}
	if err := rows.Close(); err != nil {
		return res, err
	}

	for _, p := range projects {
		cutoff := now.Add(-time.Duration(p.days) * 24 * time.Hour).UnixMilli()
		n, err := j.pruneProject(ctx, p.id, cutoff)
		res.EventsDeleted += n
		if n > 0 {
			res.PerProject[p.id] = n
		}
		if err != nil {
			return res, fmt.Errorf("project %d: %w", p.id, err)
		}
	}

	if j.opt.HourlyRetention > 0 {
		cutoff := now.Add(-j.opt.HourlyRetention).UnixMilli()
		cutoff -= cutoff % 3600000
		n, err := j.deleteChunks(ctx, `DELETE FROM issue_hourly_counts WHERE (issue_id, bucket_start) IN
			(SELECT issue_id, bucket_start FROM issue_hourly_counts WHERE bucket_start < ? LIMIT ?)`, cutoff)
		res.HourlyDeleted = n
		if err != nil {
			return res, fmt.Errorf("hourly counts: %w", err)
		}
	}

	var actDays *int64
	{
		var d *int64
		if err := j.db.Read().QueryRowContext(ctx, `SELECT activity_retention_days FROM organisation WHERE id = 1`).Scan(&d); err != nil {
			return res, err
		}
		actDays = d
	}
	if actDays != nil {
		cutoff := now.Add(-time.Duration(*actDays) * 24 * time.Hour).UnixMilli()
		n, err := j.deleteChunks(ctx, `DELETE FROM activity_log WHERE id IN
			(SELECT id FROM activity_log WHERE created_at < ? LIMIT ?)`, cutoff)
		res.ActivityDeleted = n
		if err != nil {
			return res, fmt.Errorf("activity log: %w", err)
		}
	}

	res.Duration = time.Since(start)
	err = j.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var free int64
		if err := tx.Tx.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&free); err != nil {
			return err
		}
		res.VacuumPages = min(free, int64(j.opt.VacuumPages))
		if res.VacuumPages > 0 {
			if _, err := tx.Tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, res.VacuumPages)); err != nil {
				return err
			}
		}
		perProject := make(map[string]int64, len(res.PerProject))
		for id, n := range res.PerProject {
			perProject[fmt.Sprint(id)] = n
		}
		return activity.Record(ctx, tx, now, activity.SystemActor(ActorName), activity.Entry{
			Action: "retention.run", TargetType: "org",
			Details: map[string]any{"events_deleted": res.EventsDeleted, "per_project": perProject,
				"hourly_counts_deleted": res.HourlyDeleted, "activity_deleted": res.ActivityDeleted,
				"vacuum_pages": res.VacuumPages, "duration_ms": res.Duration.Milliseconds()},
		})
	})
	return res, err
}

// pruneProject deletes the project's events older than cutoff (ms), issue by issue, in chunks.
func (j *Job) pruneProject(ctx context.Context, projectID, cutoff int64) (int64, error) {
	rows, err := j.db.Read().QueryContext(ctx, `SELECT id FROM issues WHERE project_id = ?`, projectID)
	if err != nil {
		return 0, err
	}
	var issues []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		issues = append(issues, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var total int64
	for _, id := range issues {
		n, err := j.deleteChunks(ctx, `DELETE FROM events WHERE id IN
			(SELECT id FROM events WHERE issue_id = ? AND occurred_at < ? LIMIT ?)`, id, cutoff)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// deleteChunks runs q (arguments: args, then the chunk size) in one transaction per chunk until a chunk is short.
func (j *Job) deleteChunks(ctx context.Context, q string, args ...any) (int64, error) {
	var total int64
	for {
		var n int64
		err := j.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			res, err := tx.Tx.ExecContext(ctx, q, append(append([]any{}, args...), j.opt.ChunkSize)...)
			if err != nil {
				return err
			}
			n, _ = res.RowsAffected()
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(j.opt.ChunkSize) {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// Run calls RunOnce every interval until ctx is done (the first run after one interval). wire.go starts it
// in a goroutine.
func (j *Job) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			res, err := j.RunOnce(ctx)
			if err != nil {
				j.log.Error("retention run", "err", err)
				continue
			}
			j.log.Info("retention run", "events_deleted", res.EventsDeleted, "hourly_deleted", res.HourlyDeleted,
				"activity_deleted", res.ActivityDeleted, "vacuum_pages", res.VacuumPages, "duration", res.Duration)
		}
	}
}
