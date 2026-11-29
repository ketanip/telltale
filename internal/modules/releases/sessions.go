package releases

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// Per-session flags remembered between updates so a session is counted once per outcome: SDKs send
// several updates for one sid (JS: init, then errors: 1 on every later update).
const (
	flagErrored uint8 = 1 << iota
	flagUnhandled
	flagEnded
)

// Two generations of at most sidGeneration sessions each: memory stays bounded, and a session whose
// updates are further apart than a generation may be counted twice (an approximation, like the users).
const sidGeneration = 100_000

// SessionHandler is the batch writer hook for session and sessions work units (WriterDeps.Sessions).
type SessionHandler struct{ s *Service }

// Sessions returns the errortracker.UnitHandler for session / sessions work units.
func (s *Service) Sessions() SessionHandler { return SessionHandler{s} }

type healthKey struct {
	project, bucket int64
	release, env    string
}

type healthAgg struct {
	sessions, exited, errored, crashed, abnormal, unhandled int64
	users, crashedUsers                                     sketch
	first, last                                             int64
}

// HandleUnits implements errortracker.UnitHandler. It runs on the batch writer goroutine: the batch is
// folded in memory into one row per (project, release, environment, hour started), then written in one
// transaction (per row: one primary-key read of the sketches and one upsert).
func (h SessionHandler) HandleUnits(ctx context.Context, units []ingest.WorkUnit) error {
	s := h.s
	aggs := map[healthKey]*healthAgg{}
	get := func(project int64, release, env string, started time.Time) *healthAgg {
		ms := started.UnixMilli()
		k := healthKey{project: project, bucket: ms - ms%3_600_000, release: release, env: env}
		a := aggs[k]
		if a == nil {
			a = &healthAgg{first: ms, last: ms}
			aggs[k] = a
		}
		a.first, a.last = min(a.first, ms), max(a.last, ms)
		return a
	}
	for _, u := range units {
		switch it := u.(type) {
		case *ingest.SessionItem:
			r := it.Record
			if r.Release == "" || r.Started.IsZero() {
				continue
			}
			a := get(it.ProjectID, r.Release, r.Environment, r.Started)
			s.countSession(a, r)
		case *ingest.SessionAggregateItem:
			for _, b := range it.Buckets {
				if b.Release == "" || b.Started.IsZero() {
					continue
				}
				a := get(it.ProjectID, b.Release, b.Environment, b.Started)
				total := b.Exited + b.Errored + b.Abnormal + b.Crashed + b.Unhandled
				if total <= 0 {
					continue
				}
				a.sessions += total
				a.exited += b.Exited
				a.errored += b.Errored + b.Crashed // errored counts every session that had an error, crashes too
				a.crashed += b.Crashed
				a.abnormal += b.Abnormal
				a.unhandled += b.Unhandled
				a.users.add(b.DID)
				if b.Crashed > 0 {
					a.crashedUsers.add(b.DID)
				}
			}
		}
	}
	if len(aggs) == 0 {
		return nil
	}
	keys := make([]healthKey, 0, len(aggs))
	for k := range aggs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.project != b.project {
			return a.project < b.project
		}
		if a.release != b.release {
			return a.release < b.release
		}
		if a.env != b.env {
			return a.env < b.env
		}
		return a.bucket < b.bucket
	})
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.clock.Now()
		ms := now.UnixMilli()
		actor := activity.SystemActor(ActorSessions)
		relIDs, envIDs := map[string]int64{}, map[string]int64{}
		type pr struct {
			project, release int64
		}
		seen := map[pr][2]int64{}
		var order []pr
		for _, k := range keys {
			a := aggs[k]
			relID, ok := relIDs[k.release]
			if !ok {
				id, err := releaseID(ctx, tx, k.release, ms)
				if err != nil {
					return err
				}
				relID, relIDs[k.release] = id, id
			}
			envID := int64(0)
			if k.env != "" {
				id, ok := envIDs[k.env]
				if !ok {
					var err error
					if id, err = environmentID(ctx, tx, k.env, ms); err != nil {
						return err
					}
					envIDs[k.env] = id
					if _, err := tx.ExecContext(ctx, `INSERT INTO environment_projects (project_id, environment_id, first_seen)
						VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, k.project, id, a.first); err != nil {
						return err
					}
				}
				envID = id
			}
			p := pr{k.project, relID}
			if x, ok := seen[p]; ok {
				seen[p] = [2]int64{min(x[0], a.first), max(x[1], a.last)}
			} else {
				seen[p] = [2]int64{a.first, a.last}
				order = append(order, p)
			}
			var users, crashed []byte
			err := tx.QueryRowContext(ctx, `SELECT users_hll, crashed_users_hll FROM release_health_hourly
				WHERE project_id = ? AND release_id = ? AND environment_id = ? AND bucket_start = ?`,
				k.project, relID, envID, k.bucket).Scan(&users, &crashed)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			a.users.merge(users)
			a.crashedUsers.merge(crashed)
			if _, err := tx.ExecContext(ctx, `INSERT INTO release_health_hourly (project_id, release_id, environment_id,
				bucket_start, sessions, exited, errored, crashed, abnormal, unhandled, users_hll, crashed_users_hll)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET sessions = sessions + excluded.sessions, exited = exited + excluded.exited,
				errored = errored + excluded.errored, crashed = crashed + excluded.crashed,
				abnormal = abnormal + excluded.abnormal, unhandled = unhandled + excluded.unhandled,
				users_hll = excluded.users_hll, crashed_users_hll = excluded.crashed_users_hll`,
				k.project, relID, envID, k.bucket, a.sessions, a.exited, a.errored, a.crashed, a.abnormal, a.unhandled,
				blob(a.users), blob(a.crashedUsers)); err != nil {
				return err
			}
		}
		versions := map[int64]string{}
		for v, id := range relIDs {
			versions[id] = v
		}
		sort.Slice(order, func(i, j int) bool {
			if order[i].release != order[j].release {
				return order[i].release < order[j].release
			}
			return order[i].project < order[j].project
		})
		for _, p := range order {
			x := seen[p]
			if err := s.associate(ctx, tx, now, actor, p.project, p.release, versions[p.release], x[0], x[1]); err != nil {
				return err
			}
		}
		return nil
	})
}

func blob(s sketch) []byte {
	if len(s) == 0 {
		return []byte{}
	}
	return s
}

// countSession adds one session update to a, once per outcome per sid.
func (s *Service) countSession(a *healthAgg, r ingest.SessionRecord) {
	s.sidMu.Lock()
	defer s.sidMu.Unlock()
	flags, ok := s.sidCur[r.SID]
	if !ok {
		flags = s.sidPrev[r.SID]
	}
	newFlags := flags
	if r.Init {
		a.sessions++
		a.users.add(r.DID)
	}
	errored := r.Errors > 0 || r.Status == "errored" || r.Status == "crashed"
	if errored && flags&flagErrored == 0 {
		a.errored++
		newFlags |= flagErrored
	}
	if r.Status == "unhandled" && flags&flagUnhandled == 0 {
		a.unhandled++
		newFlags |= flagUnhandled
	}
	if flags&flagEnded == 0 {
		switch r.Status {
		case "exited":
			a.exited++
			newFlags |= flagEnded
		case "crashed":
			a.crashed++
			a.crashedUsers.add(r.DID)
			newFlags |= flagEnded
		case "abnormal":
			a.abnormal++
			newFlags |= flagEnded
		}
	}
	if newFlags != 0 && (newFlags != flags || !ok) {
		if len(s.sidCur) >= sidGeneration {
			s.sidPrev, s.sidCur = s.sidCur, make(map[string]uint8, sidGeneration/4)
		}
		s.sidCur[r.SID] = newFlags
	}
}

// --- health reads --------------------------------------------------------------------------------------

// Health is release health over a time range.
type Health struct {
	Sessions     int64
	Exited       int64 // ended healthy
	Errored      int64 // had at least one error (crashed included)
	Crashed      int64
	Abnormal     int64
	Unhandled    int64
	Users        int64 // distinct users (approximate)
	CrashedUsers int64 // distinct users with a crashed session (approximate)
	// CrashFreeSessions / CrashFreeUsers are 0-100 (percent); nil when there were no sessions / users.
	CrashFreeSessions *float64
	CrashFreeUsers    *float64
}

// HealthBucket is one hour of a health series.
type HealthBucket struct {
	Start time.Time
	Health
}

// HealthQuery selects health rows: a project, optionally one release (version) and one environment, in
// [From, To) (both required; hours).
type HealthQuery struct {
	ProjectID   int64
	Release     string // "" = every release
	Environment string // "" = every environment
	From, To    time.Time
}

// ReleaseHealth returns the totals over the range and the hourly series. Unknown release or environment
// names give empty results, not errors.
func (s *Service) ReleaseHealth(ctx context.Context, q HealthQuery) (Health, []HealthBucket, error) {
	if q.ProjectID <= 0 || q.From.IsZero() || q.To.IsZero() || !q.From.Before(q.To) {
		return Health{}, nil, ErrInvalid
	}
	where := `h.project_id = ? AND h.bucket_start >= ? AND h.bucket_start < ?`
	args := []any{q.ProjectID, q.From.UnixMilli(), q.To.UnixMilli()}
	if q.Release != "" {
		where += ` AND h.release_id = (SELECT id FROM releases WHERE version = ?)`
		args = append(args, q.Release)
	}
	if q.Environment != "" {
		where += ` AND h.environment_id = (SELECT id FROM environments WHERE name = ?)`
		args = append(args, q.Environment)
	}
	rows, err := s.db.Read().QueryContext(ctx, `SELECT h.bucket_start, h.sessions, h.exited, h.errored, h.crashed, h.abnormal,
		h.unhandled, h.users_hll, h.crashed_users_hll FROM release_health_hourly h WHERE `+where+` ORDER BY h.bucket_start`, args...)
	if err != nil {
		return Health{}, nil, err
	}
	defer rows.Close()
	var total healthAgg
	var series []HealthBucket
	var cur *healthAgg
	var curStart int64 = -1
	flushCur := func() {
		if cur != nil {
			series = append(series, HealthBucket{Start: time.UnixMilli(curStart).UTC(), Health: cur.health()})
		}
	}
	for rows.Next() {
		var start int64
		var x healthAgg
		var u, c []byte
		if err := rows.Scan(&start, &x.sessions, &x.exited, &x.errored, &x.crashed, &x.abnormal, &x.unhandled, &u, &c); err != nil {
			return Health{}, nil, err
		}
		if start != curStart {
			flushCur()
			cur, curStart = &healthAgg{}, start
		}
		for _, a := range []*healthAgg{cur, &total} {
			a.sessions += x.sessions
			a.exited += x.exited
			a.errored += x.errored
			a.crashed += x.crashed
			a.abnormal += x.abnormal
			a.unhandled += x.unhandled
			a.users.merge(u)
			a.crashedUsers.merge(c)
		}
	}
	if err := rows.Err(); err != nil {
		return Health{}, nil, err
	}
	flushCur()
	return total.health(), series, nil
}

func (a *healthAgg) health() Health {
	h := Health{Sessions: a.sessions, Exited: a.exited, Errored: a.errored, Crashed: a.crashed, Abnormal: a.abnormal,
		Unhandled: a.unhandled, Users: a.users.estimate(), CrashedUsers: a.crashedUsers.estimate()}
	if h.CrashedUsers > h.Users {
		h.CrashedUsers = h.Users
	}
	if h.Sessions > 0 {
		v := 100 * (1 - float64(min(h.Crashed, h.Sessions))/float64(h.Sessions))
		h.CrashFreeSessions = &v
	}
	if h.Users > 0 {
		v := 100 * (1 - float64(h.CrashedUsers)/float64(h.Users))
		h.CrashFreeUsers = &v
	}
	return h
}
