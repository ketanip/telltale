package monitors

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/eventbus"
)

// Most monitors handled per scheduler step; the rest wait for the next tick.
const (
	maxDuePerTick = 500
	pruneEvery    = time.Hour
	pruneChunk    = 5000
)

// Run is the scheduler: until ctx ends it detects missed check-ins and timed-out runs every Options.Tick,
// runs due uptime checks every Options.UptimeTick and prunes old check-ins hourly. wire.go starts it in
// its own goroutine.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(s.opts.UptimeTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := s.RunUptime(ctx); err != nil && ctx.Err() == nil {
					s.log.Error("uptime checks failed", "err", err)
				}
			}
		}
	}()
	t := time.NewTicker(s.opts.Tick)
	defer t.Stop()
	lastPrune := time.Time{}
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-t.C:
			if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("monitor scheduler failed", "err", err)
			}
			if now := s.clock.Now(); now.Sub(lastPrune) >= pruneEvery {
				lastPrune = now
				if n, err := s.Prune(ctx); err != nil && ctx.Err() == nil {
					s.log.Error("check-in pruning failed", "err", err)
				} else if n > 0 {
					s.log.Info("old check-ins pruned", "rows", n)
				}
			}
		}
	}
}

// Tick runs one round of missed and timeout detection (one transaction) and publishes its events.
func (s *Service) Tick(ctx context.Context) error {
	var evs []eventbus.Event
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		evs = evs[:0]
		now := s.clock.Now()
		missed, err := s.markMissed(ctx, tx, now)
		if err != nil {
			return err
		}
		timeouts, err := s.markTimeouts(ctx, tx, now)
		if err != nil {
			return err
		}
		evs = append(missed, timeouts...)
		return nil
	})
	if err != nil {
		return err
	}
	s.publish(ctx, evs)
	return nil
}

// markMissed records a missed check-in for every active cron / heartbeat monitor whose slot + margin has
// passed (index monitors_due), then moves its next slot past now (one missed row per outage, however many
// slots passed while Telltale was down).
func (s *Service) markMissed(ctx context.Context, tx bun.Tx, now time.Time) ([]eventbus.Event, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+monitorCols+` FROM monitors
		WHERE kind IN ('cron', 'heartbeat') AND next_due_at <= ? ORDER BY next_due_at LIMIT ?`, now.UnixMilli(), maxDuePerTick)
	if err != nil {
		return nil, err
	}
	var due []*Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		due = append(due, m)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var evs []eventbus.Event
	nowMs := now.UnixMilli()
	for _, m := range due {
		if !m.Active() || m.NextExpectedAt == nil {
			continue
		}
		slot := *m.NextExpectedAt
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO check_ins (monitor_id, status, expected_at, started_at, finished_at,
			created_at, updated_at) VALUES (?, 'missed', ?, ?, ?, ?, ?) RETURNING id`,
			m.ID, slot.UnixMilli(), slot.UnixMilli(), slot.UnixMilli(), nowMs, nowMs).Scan(&id); err != nil {
			return nil, fmt.Errorf("missed check-in: %w", err)
		}
		prev := m.Status
		ev := outcome(m, CheckInMissed, now, "no check-in by the expected time", id, slot)
		m.LastCheckInStatus = CheckInMissed
		advance(m, now)
		if err := saveState(ctx, tx, m, now); err != nil {
			return nil, err
		}
		if err := recordStatusChange(ctx, tx, now, ActorScheduler, m, prev, "missed"); err != nil {
			return nil, err
		}
		if ev != nil {
			evs = append(evs, ev)
		}
	}
	return evs, nil
}

// markTimeouts turns runs still in_progress after max_runtime into timeouts (index check_ins_in_progress).
func (s *Service) markTimeouts(ctx context.Context, tx bun.Tx, now time.Time) ([]eventbus.Event, error) {
	// The shortest max_runtime is one minute, so nothing that started in the last minute can time out.
	rows, err := tx.QueryContext(ctx, `SELECT c.id, c.monitor_id, c.started_at, m.max_runtime FROM check_ins c
		JOIN monitors m ON m.id = c.monitor_id
		WHERE c.status = 'in_progress' AND c.started_at <= ? ORDER BY c.started_at LIMIT ?`,
		now.Add(-time.Minute).UnixMilli(), maxDuePerTick)
	if err != nil {
		return nil, err
	}
	type open struct{ id, monitor, started, maxRuntime int64 }
	var expired []open
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.id, &o.monitor, &o.started, &o.maxRuntime); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if o.started+o.maxRuntime*60_000 <= now.UnixMilli() {
			expired = append(expired, o)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var evs []eventbus.Event
	nowMs := now.UnixMilli()
	for _, o := range expired {
		if _, err := tx.ExecContext(ctx, `UPDATE check_ins SET status = 'timeout', finished_at = ?, duration_ms = ?,
			updated_at = ? WHERE id = ?`, nowMs, nowMs-o.started, nowMs, o.id); err != nil {
			return nil, err
		}
		m, err := getMonitor(ctx, tx, "id = ?", o.monitor)
		if err != nil {
			return nil, err
		}
		prev := m.Status
		ev := outcome(m, CheckInTimeout, now, fmt.Sprintf("still running after %d minutes", m.MaxRuntime), o.id, time.Time{})
		m.LastCheckInStatus = CheckInTimeout
		if err := saveState(ctx, tx, m, now); err != nil {
			return nil, err
		}
		if err := recordStatusChange(ctx, tx, now, ActorScheduler, m, prev, "timeout"); err != nil {
			return nil, err
		}
		if ev != nil {
			evs = append(evs, ev)
		}
	}
	return evs, nil
}

// RunUptime runs every due uptime check (index monitors_due), at most UptimeConcurrency at a time, waits
// for them and writes all results in one transaction.
func (s *Service) RunUptime(ctx context.Context) error {
	now := s.clock.Now()
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+monitorCols+` FROM monitors
		WHERE kind = 'uptime' AND next_due_at <= ? ORDER BY next_due_at LIMIT ?`, now.UnixMilli(), maxDuePerTick)
	if err != nil {
		return err
	}
	var due []*Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			_ = rows.Close()
			return err
		}
		due = append(due, m)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(due) == 0 {
		return rows.Err()
	}
	type result struct {
		m   *Monitor
		res UptimeResult
		ok  bool
		at  time.Time
	}
	results := make([]result, 0, len(due))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, s.opts.UptimeConcurrency)
	for _, m := range due {
		if !m.Active() || m.Uptime == nil || !s.claim(m.ID) {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(m *Monitor) {
			defer func() { <-sem; wg.Done() }()
			res, ok := runCheck(ctx, s.http, m.Uptime)
			mu.Lock()
			results = append(results, result{m, res, ok, s.clock.Now()})
			mu.Unlock()
		}(m)
	}
	wg.Wait()
	defer func() {
		for _, r := range results {
			s.release(r.m.ID)
		}
	}()
	if len(results) == 0 || ctx.Err() != nil {
		return ctx.Err()
	}
	var evs []eventbus.Event
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		evs = evs[:0]
		for _, r := range results {
			// Re-read: the monitor may have been paused, edited or deleted while the request ran.
			m, err := getMonitor(ctx, tx, "id = ?", r.m.ID)
			if err == ErrNotFound {
				continue
			}
			if err != nil {
				return err
			}
			if !m.Active() || m.Kind != KindUptime {
				continue
			}
			failed := int64(0)
			if !r.ok {
				failed = 1
			}
			bucket := r.at.UnixMilli() - r.at.UnixMilli()%3_600_000
			if _, err := tx.ExecContext(ctx, `INSERT INTO uptime_hourly (monitor_id, bucket_start, checks, failures, total_ms)
				VALUES (?, ?, 1, ?, ?) ON CONFLICT DO UPDATE SET checks = checks + 1, failures = failures + excluded.failures,
				total_ms = total_ms + excluded.total_ms`, m.ID, bucket, failed, max(r.res.DurationMs, 0)); err != nil {
				return err
			}
			prev := m.Status
			st := CheckInOK
			if !r.ok {
				st = CheckInError
			}
			ev := outcome(m, st, r.at, r.res.Error, 0, time.Time{})
			at := r.at
			next := r.at.Add(time.Duration(m.Schedule.Value) * time.Second)
			m.LastCheckInAt, m.LastCheckInStatus, m.UptimeLastResult, m.NextDueAt = &at, st, r.res, &next
			if err := saveState(ctx, tx, m, r.at); err != nil {
				return err
			}
			if err := recordStatusChange(ctx, tx, r.at, ActorScheduler, m, prev, r.res.Error); err != nil {
				return err
			}
			if ev != nil {
				evs = append(evs, ev)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.publish(ctx, evs)
	return nil
}

func (s *Service) claim(id int64) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.inflight[id] {
		return false
	}
	s.inflight[id] = true
	return true
}

func (s *Service) release(id int64) {
	s.inflightMu.Lock()
	delete(s.inflight, id)
	s.inflightMu.Unlock()
}

// Prune deletes check-ins and hourly uptime results older than the retention, per monitor through the
// (monitor_id, started_at) and (monitor_id, bucket_start) indexes, in chunks so no transaction is long.
// In-progress check-ins are kept.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	cutoff := s.clock.Now().Add(-s.opts.CheckInRetention).UnixMilli()
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id FROM monitors`)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var total int64
	for _, id := range ids {
		for {
			var n int64
			err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
				res, err := tx.ExecContext(ctx, `DELETE FROM check_ins WHERE id IN (SELECT id FROM check_ins
					WHERE monitor_id = ? AND started_at < ? AND status <> 'in_progress' LIMIT ?)`, id, cutoff, pruneChunk)
				if err != nil {
					return err
				}
				n, _ = res.RowsAffected()
				if _, err := tx.ExecContext(ctx, `DELETE FROM uptime_hourly WHERE monitor_id = ? AND bucket_start < ?`, id, cutoff); err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				return total, err
			}
			total += n
			if n < pruneChunk {
				break
			}
		}
	}
	return total, nil
}
