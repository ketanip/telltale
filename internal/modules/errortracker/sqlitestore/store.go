// Package sqlitestore is the SQLite adapter of errortracker.Store: the batch writer's transaction,
// following docs/specs/2026-11-29-schema-design.md section 6 statement by statement.
//
// Caches (names → ids, (project, hash) → issue, (issue, tag key) → values_seen) are exact because the
// batch writer is the only writer of these tables (rule 6). They are filled while a transaction runs
// into a staging area and copied into the caches only after it commits, so a rolled-back batch never
// leaves an id behind that does not exist. Paths that delete or merge issues (4.3) must call
// Invalidate through the writer.
package sqlitestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

func init() {
	errortracker.StoreDrivers.Register(db.Engine, func(cfg errortracker.StoreConfig) (errortracker.Store, error) {
		d, ok := cfg.DB.(*db.DB)
		if !ok || d == nil {
			return nil, fmt.Errorf("sqlitestore: StoreConfig.DB must be a *db.DB, got %T", cfg.DB)
		}
		return New(d, cfg), nil
	})
}

// Cache bounds: past these the cache is emptied and refilled from the primary keys on demand.
const (
	maxIssueCache = 1 << 20
	maxTagCache   = 1 << 19
	maxNameCache  = 1 << 16
)

// Rows per multi-row statement (host parameters stay far below SQLite's 32,766).
const (
	eventChunk = 500 // 16 columns
	userChunk  = 500 // 3 columns
	idChunk    = 500
)

// ActorName is the activity_log actor name of the writer's system actions (D18).
const ActorName = "ingest"

// Store is the SQLite errortracker.Store.
type Store struct {
	db     *db.DB
	clock  clock.Clock
	log    *slog.Logger
	tagCap int64

	releases    map[string]int64
	envs        map[string]int64
	envProjects map[pair]struct{}
	issues      map[fpKey]int64
	tagSeen     map[tagKey]int64

	// stale is set by Invalidate (any goroutine) and acted on at the start of the next write transaction,
	// on the writer goroutine, which is the only one that touches the maps.
	stale atomic.Bool
}

type pair struct{ a, b int64 }

type fpKey struct {
	project int64
	hash    errortracker.Hash
}

type tagKey struct {
	issue int64
	key   string
}

// New returns a store on d. Prefer opening it through errortracker.StoreDrivers.
func New(d *db.DB, cfg errortracker.StoreConfig) *Store {
	s := &Store{db: d, clock: cfg.Clock, log: cfg.Logger, tagCap: int64(cfg.TagValueCap)}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.tagCap <= 0 {
		s.tagCap = errortracker.DefaultTagValueCap
	}
	s.reset()
	s.releases = map[string]int64{}
	s.envs = map[string]int64{}
	s.envProjects = map[pair]struct{}{}
	return s
}

// Invalidate forgets the issue and tag caches (after a merge or delete of issues). It is safe to call from
// any goroutine, inside or after the transaction that changed the issues: it only raises a flag, and the
// next WriteEvents empties the caches inside its own transaction, after the merge or delete has committed.
func (s *Store) Invalidate() { s.stale.Store(true) }

func (s *Store) reset() {
	s.issues = map[fpKey]int64{}
	s.tagSeen = map[tagKey]int64{}
}

// staged holds cache entries learned inside the running transaction.
type staged struct {
	releases    map[string]int64
	envs        map[string]int64
	envProjects map[pair]struct{}
	issues      map[fpKey]int64
	tagSeen     map[tagKey]int64
}

func newStaged() *staged {
	return &staged{releases: map[string]int64{}, envs: map[string]int64{}, envProjects: map[pair]struct{}{},
		issues: map[fpKey]int64{}, tagSeen: map[tagKey]int64{}}
}

func (s *Store) commit(st *staged) {
	if len(s.releases)+len(st.releases) > maxNameCache {
		s.releases = map[string]int64{}
	}
	if len(s.envs)+len(st.envs) > maxNameCache {
		s.envs = map[string]int64{}
	}
	if len(s.envProjects)+len(st.envProjects) > maxNameCache {
		s.envProjects = map[pair]struct{}{}
	}
	if len(s.issues)+len(st.issues) > maxIssueCache {
		s.issues = map[fpKey]int64{}
	}
	if len(s.tagSeen)+len(st.tagSeen) > maxTagCache {
		s.tagSeen = map[tagKey]int64{}
	}
	for k, v := range st.releases {
		s.releases[k] = v
	}
	for k, v := range st.envs {
		s.envs[k] = v
	}
	for k := range st.envProjects {
		s.envProjects[k] = struct{}{}
	}
	for k, v := range st.issues {
		s.issues[k] = v
	}
	for k, v := range st.tagSeen {
		s.tagSeen[k] = v
	}
}

// WriteEvents implements errortracker.Store: one db.Write per call.
func (s *Store) WriteEvents(ctx context.Context, evs []*errortracker.PreparedEvent) (errortracker.WriteResult, error) {
	var res errortracker.WriteResult
	var st *staged
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if s.stale.Swap(false) {
			s.reset()
		}
		st, res = newStaged(), errortracker.WriteResult{}
		b := &txn{s: s, btx: tx, tx: tx.Tx, st: st, res: &res, now: s.clock.Now().UnixMilli(), stmts: map[string]*sql.Stmt{}}
		defer b.closeStmts()
		return b.write(ctx, evs)
	})
	if err != nil {
		return errortracker.WriteResult{}, err
	}
	s.commit(st)
	return res, nil
}

// txn is one batch transaction.
type txn struct {
	s     *Store
	btx   bun.Tx // the same transaction as tx, for helpers that take bun.IDB
	tx    *sql.Tx
	st    *staged
	res   *errortracker.WriteResult
	now   int64
	stmts map[string]*sql.Stmt

	relNames map[int64]string
}

func (b *txn) stmt(ctx context.Context, q string) (*sql.Stmt, error) {
	if st, ok := b.stmts[q]; ok {
		return st, nil
	}
	st, err := b.tx.PrepareContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("prepare %.60q: %w", q, err)
	}
	b.stmts[q] = st
	return st, nil
}

func (b *txn) closeStmts() {
	for _, st := range b.stmts {
		_ = st.Close()
	}
}

func (b *txn) exec(ctx context.Context, q string, args ...any) error {
	st, err := b.stmt(ctx, q)
	if err != nil {
		return err
	}
	_, err = st.ExecContext(ctx, args...)
	return err
}

func (b *txn) queryRow(ctx context.Context, q string, args ...any) (*sql.Row, error) {
	st, err := b.stmt(ctx, q)
	if err != nil {
		return nil, err
	}
	return st.QueryRowContext(ctx, args...), nil
}

// group is the events of one (project, hash) in this batch.
type group struct {
	key     fpKey
	events  []*errortracker.PreparedEvent
	issueID int64
	isNew   bool
	dropped bool
}

type evKey struct {
	project int64
	id      [16]byte
}

func (b *txn) dup(e *errortracker.PreparedEvent) {
	b.res.Duplicates = append(b.res.Duplicates, errortracker.Duplicate{ProjectID: e.ProjectID, KeyID: e.KeyID,
		EventID: e.EventIDHex, Received: e.ReceivedAt})
}

func (b *txn) write(ctx context.Context, all []*errortracker.PreparedEvent) error {
	// 0. Duplicates inside the batch: the first one wins.
	seen := make(map[evKey]bool, len(all))
	evs := make([]*errortracker.PreparedEvent, 0, len(all))
	for _, e := range all {
		k := evKey{e.ProjectID, e.EventID}
		if seen[k] {
			b.dup(e)
			continue
		}
		seen[k] = true
		evs = append(evs, e)
	}

	// 1. Names → ids.
	relIDs, err := b.resolveNames(ctx, evs, "releases", "version", func(e *errortracker.PreparedEvent) string { return e.Release },
		b.s.releases, b.st.releases)
	if err != nil {
		return err
	}
	envIDs, err := b.resolveNames(ctx, evs, "environments", "name", func(e *errortracker.PreparedEvent) string { return e.Environment },
		b.s.envs, b.st.envs)
	if err != nil {
		return err
	}
	b.relNames = make(map[int64]string, len(relIDs))
	for n, id := range relIDs {
		b.relNames[id] = n
	}

	// 1b. Resolve in next release: a release new to its project fills in the issues waiting for it, before
	// step 5 compares releases (schema spec 3.4; must run before step 8 writes release_projects).
	if err := b.assignNextReleases(ctx, evs, relIDs); err != nil {
		return err
	}

	// 2. Hash → issue (new issues: short ids, issue rows, fingerprints).
	groups, err := b.resolveIssues(ctx, evs, relIDs)
	if err != nil {
		return err
	}
	if err := b.activityCreated(ctx); err != nil {
		return err
	}

	// 3. Events.
	var rows []*eventRow
	for _, g := range groups {
		if g.dropped {
			continue
		}
		for _, e := range g.events {
			rows = append(rows, &eventRow{e: e, issueID: g.issueID, releaseID: relIDs[e.Release], envID: envIDs[e.Environment]})
		}
	}
	// Arrival order (events.id is the arrival order).
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].e.ReceivedAt < rows[j].e.ReceivedAt })
	inserted, err := b.insertEvents(ctx, rows)
	if err != nil {
		return err
	}
	stored := rows[:0]
	for _, r := range rows {
		if inserted[evKey{r.e.ProjectID, r.e.EventID}] {
			stored = append(stored, r)
		} else {
			b.dup(r.e)
		}
	}
	b.res.Inserted = len(stored)
	if len(stored) == 0 {
		return nil
	}

	aggs, order := aggregate(stored)

	// 4. Affected users.
	if err := b.insertUsers(ctx, aggs, order); err != nil {
		return err
	}
	// 5. Issue state, counters, regressions, un-snoozes, activity.
	if err := b.updateIssues(ctx, aggs, order); err != nil {
		return err
	}
	// 6. Tags.
	if err := b.writeTags(ctx, aggs, order, groups); err != nil {
		return err
	}
	// 7. Hourly counts.
	for _, id := range order {
		a := aggs[id]
		hours := sortedKeys(a.hours)
		for _, h := range hours {
			if err := b.exec(ctx, `INSERT INTO issue_hourly_counts (issue_id, bucket_start, times_seen) VALUES (?, ?, ?)
				ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen`, id, h, a.hours[h]); err != nil {
				return fmt.Errorf("hourly counts: %w", err)
			}
		}
	}
	// 8. Release and environment per project.
	return b.writeProjectNames(ctx, stored, groups)
}

// resolveNames maps the distinct non-empty names of the batch to ids (INSERT ... ON CONFLICT DO
// NOTHING, then SELECT id), using and filling the cache.
func (b *txn) resolveNames(ctx context.Context, evs []*errortracker.PreparedEvent, table, col string,
	name func(*errortracker.PreparedEvent) string, cache, stage map[string]int64) (map[string]int64, error) {
	out := map[string]int64{}
	var missing []string
	for _, e := range evs {
		n := name(e)
		if n == "" {
			continue
		}
		if _, ok := out[n]; ok {
			continue
		}
		if id, ok := cache[n]; ok {
			out[n] = id
			continue
		}
		out[n] = 0
		missing = append(missing, n)
	}
	sort.Strings(missing)
	ins := fmt.Sprintf(`INSERT INTO %s (%s, created_at) VALUES (?, ?) ON CONFLICT (%s) DO NOTHING`, table, col, col)
	sel := fmt.Sprintf(`SELECT id FROM %s WHERE %s = ?`, table, col)
	for _, n := range missing {
		if err := b.exec(ctx, ins, n, b.now); err != nil {
			return nil, fmt.Errorf("%s: %w", table, err)
		}
		row, err := b.queryRow(ctx, sel, n)
		if err != nil {
			return nil, err
		}
		var id int64
		if err := row.Scan(&id); err != nil {
			return nil, fmt.Errorf("%s id: %w", table, err)
		}
		out[n] = id
		stage[n] = id
	}
	return out, nil
}

func (b *txn) resolveIssues(ctx context.Context, evs []*errortracker.PreparedEvent, relIDs map[string]int64) ([]*group, error) {
	byKey := map[fpKey]*group{}
	var groups []*group
	for _, e := range evs {
		k := fpKey{e.ProjectID, e.Group.Hash}
		g := byKey[k]
		if g == nil {
			g = &group{key: k}
			byKey[k] = g
			groups = append(groups, g)
		}
		g.events = append(g.events, e)
	}
	sort.Slice(groups, func(i, j int) bool {
		a, c := groups[i].key, groups[j].key
		if a.project != c.project {
			return a.project < c.project
		}
		return string(a.hash[:]) < string(c.hash[:])
	})
	newByProject := map[int64][]*group{}
	var projects []int64
	for _, g := range groups {
		if id, ok := b.s.issues[g.key]; ok {
			g.issueID = id
			continue
		}
		row, err := b.queryRow(ctx, `SELECT issue_id FROM issue_fingerprints WHERE project_id = ? AND hash = ?`, g.key.project, g.key.hash[:])
		if err != nil {
			return nil, err
		}
		switch err := row.Scan(&g.issueID); {
		case err == nil:
			b.st.issues[g.key] = g.issueID
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return nil, fmt.Errorf("fingerprint lookup: %w", err)
		}
		// A new hash. Its events may still be stored already (an SDK resend after a grouping change):
		// drop those first, so no issue is created without an event.
		kept := g.events[:0]
		for _, e := range g.events {
			row, err := b.queryRow(ctx, `SELECT 1 FROM events WHERE project_id = ? AND event_id = ?`, e.ProjectID, e.EventID[:])
			if err != nil {
				return nil, err
			}
			var one int
			switch err := row.Scan(&one); {
			case err == nil:
				b.dup(e)
				continue
			case !errors.Is(err, sql.ErrNoRows):
				return nil, fmt.Errorf("event lookup: %w", err)
			}
			kept = append(kept, e)
		}
		g.events = kept
		if len(kept) == 0 {
			g.dropped = true
			continue
		}
		g.isNew = true
		if newByProject[g.key.project] == nil {
			projects = append(projects, g.key.project)
		}
		newByProject[g.key.project] = append(newByProject[g.key.project], g)
	}
	for _, p := range projects {
		gs := newByProject[p]
		row, err := b.queryRow(ctx, `UPDATE projects SET last_short_id = last_short_id + ? WHERE id = ? RETURNING last_short_id`, len(gs), p)
		if err != nil {
			return nil, err
		}
		var last int64
		if err := row.Scan(&last); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				// The project was deleted after ingest accepted its events.
				n := 0
				for _, g := range gs {
					g.dropped = true
					n += len(g.events)
				}
				b.res.Dropped += n
				b.s.log.Warn("events dropped: project no longer exists", "project_id", p, "events", n)
				continue
			}
			return nil, fmt.Errorf("short id: %w", err)
		}
		for i, g := range gs {
			if err := b.createIssue(ctx, g, last-int64(len(gs))+1+int64(i), relIDs); err != nil {
				return nil, err
			}
		}
	}
	// Existing issues whose project vanished cannot exist (FK cascade), so nothing else is dropped.
	return groups, nil
}

func (b *txn) createIssue(ctx context.Context, g *group, shortID int64, relIDs map[string]int64) error {
	first := g.events[0]
	minOcc, maxOcc := first.OccurredAt, first.OccurredAt
	for _, e := range g.events {
		if e.OccurredAt < first.OccurredAt || (e.OccurredAt == first.OccurredAt && e.ReceivedAt < first.ReceivedAt) {
			first = e
		}
		minOcc, maxOcc = min(minOcc, e.OccurredAt), max(maxOcc, e.OccurredAt)
	}
	var rel any
	if id := relIDs[first.Release]; id != 0 {
		rel = id
	}
	gr := first.Group
	row, err := b.queryRow(ctx, `INSERT INTO issues (project_id, short_id, type, title, culprit, level, platform, metadata,
		first_seen, last_seen, first_release_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		g.key.project, shortID, gr.Type, gr.Title, gr.Culprit, first.Level, first.Platform, gr.Metadata,
		minOcc, maxOcc, rel, b.now)
	if err != nil {
		return err
	}
	if err := row.Scan(&g.issueID); err != nil {
		return fmt.Errorf("insert issue: %w", err)
	}
	if err := b.exec(ctx, `INSERT INTO issue_fingerprints (project_id, hash, issue_id, created_at) VALUES (?, ?, ?, ?)`,
		g.key.project, g.key.hash[:], g.issueID, b.now); err != nil {
		return fmt.Errorf("insert fingerprint: %w", err)
	}
	b.st.issues[g.key] = g.issueID
	b.res.Created = append(b.res.Created, errortracker.IssueCreated{
		IssueID: g.issueID, ProjectID: g.key.project, ShortID: shortID, Type: gr.Type, Title: gr.Title,
		Culprit: gr.Culprit, Level: first.Level, Platform: first.Platform, Release: first.Release,
		EventID: first.EventIDHex, FirstSeen: time.UnixMilli(minOcc).UTC(),
	})
	return nil
}

type eventRow struct {
	e         *errortracker.PreparedEvent
	issueID   int64
	releaseID int64
	envID     int64
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

const eventCols = `(project_id, issue_id, event_id, received_at, occurred_at, level, platform, release_id,
	environment_id, user_hash, handled, title, culprit, payload_format, payload_size, payload)`

func eventInsertSQL(n int) string {
	var sb strings.Builder
	sb.WriteString("INSERT INTO events ")
	sb.WriteString(eventCols)
	sb.WriteString(" VALUES ")
	for i := range n {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString("(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
	}
	sb.WriteString(" ON CONFLICT (project_id, event_id) DO NOTHING RETURNING project_id, event_id")
	return sb.String()
}

// insertEvents runs the multi-row insert and returns the events actually stored.
func (b *txn) insertEvents(ctx context.Context, rows []*eventRow) (map[evKey]bool, error) {
	out := make(map[evKey]bool, len(rows))
	args := make([]any, 0, eventChunk*16)
	for start := 0; start < len(rows); start += eventChunk {
		chunk := rows[start:min(start+eventChunk, len(rows))]
		args = args[:0]
		for _, r := range chunk {
			e := r.e
			var uh any
			if e.HasUser {
				uh = e.UserHash
			}
			handled := 0
			if e.Handled {
				handled = 1
			}
			args = append(args, e.ProjectID, r.issueID, e.EventID[:], e.ReceivedAt, e.OccurredAt, e.Level, e.Platform,
				nullID(r.releaseID), nullID(r.envID), uh, handled, e.Group.Title, e.Group.Culprit,
				errortracker.PayloadFormatZstd, e.PayloadSize, e.Payload)
		}
		st, err := b.stmt(ctx, eventInsertSQL(len(chunk)))
		if err != nil {
			return nil, err
		}
		rs, err := st.QueryContext(ctx, args...)
		if err != nil {
			return nil, fmt.Errorf("insert events: %w", err)
		}
		for rs.Next() {
			var k evKey
			var id []byte
			if err := rs.Scan(&k.project, &id); err != nil {
				_ = rs.Close()
				return nil, err
			}
			copy(k.id[:], id)
			out[k] = true
		}
		if err := rs.Close(); err != nil {
			return nil, err
		}
		if err := rs.Err(); err != nil {
			return nil, fmt.Errorf("insert events: %w", err)
		}
	}
	return out, nil
}

// issueAgg is what the stored events of one issue add.
type issueAgg struct {
	project       int64
	count         int64
	minOcc        int64
	maxOcc        int64
	users         map[int64]int64 // user_hash → first seen
	newUsers      int64
	tags          map[string]map[string]*tagAgg
	tagCounts     map[string]int64
	hours         map[int64]int64
	newestRelease int64
	anyNoRelease  bool
	lastEventID   string
}

type tagAgg struct{ count, first, last int64 }

func aggregate(rows []*eventRow) (map[int64]*issueAgg, []int64) {
	aggs := map[int64]*issueAgg{}
	var order []int64
	for _, r := range rows {
		a := aggs[r.issueID]
		e := r.e
		if a == nil {
			a = &issueAgg{project: e.ProjectID, minOcc: e.OccurredAt, maxOcc: e.OccurredAt, users: map[int64]int64{},
				tags: map[string]map[string]*tagAgg{}, tagCounts: map[string]int64{}, hours: map[int64]int64{}}
			aggs[r.issueID] = a
			order = append(order, r.issueID)
		}
		a.count++
		a.minOcc, a.maxOcc = min(a.minOcc, e.OccurredAt), max(a.maxOcc, e.OccurredAt)
		a.lastEventID = e.EventIDHex
		if r.releaseID == 0 {
			a.anyNoRelease = true
		} else {
			a.newestRelease = max(a.newestRelease, r.releaseID)
		}
		if e.HasUser {
			if fs, ok := a.users[e.UserHash]; !ok || e.OccurredAt < fs {
				a.users[e.UserHash] = e.OccurredAt
			}
		}
		a.hours[e.OccurredAt-((e.OccurredAt%3600000)+3600000)%3600000]++
		for _, t := range e.Tags {
			vals := a.tags[t.Key]
			if vals == nil {
				vals = map[string]*tagAgg{}
				a.tags[t.Key] = vals
			}
			v := vals[t.Value]
			if v == nil {
				v = &tagAgg{first: e.OccurredAt, last: e.OccurredAt}
				vals[t.Value] = v
			}
			v.count++
			v.first, v.last = min(v.first, e.OccurredAt), max(v.last, e.OccurredAt)
			a.tagCounts[t.Key]++
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	return aggs, order
}

func (b *txn) insertUsers(ctx context.Context, aggs map[int64]*issueAgg, order []int64) error {
	type ur struct{ issue, hash, first int64 }
	var rows []ur
	for _, id := range order {
		a := aggs[id]
		hs := sortedKeys(a.users)
		for _, h := range hs {
			rows = append(rows, ur{id, h, a.users[h]})
		}
	}
	args := make([]any, 0, userChunk*3)
	for start := 0; start < len(rows); start += userChunk {
		chunk := rows[start:min(start+userChunk, len(rows))]
		args = args[:0]
		var sb strings.Builder
		sb.WriteString("INSERT INTO issue_users (issue_id, user_hash, first_seen) VALUES ")
		for i, r := range chunk {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString("(?,?,?)")
			args = append(args, r.issue, r.hash, r.first)
		}
		sb.WriteString(" ON CONFLICT DO NOTHING RETURNING issue_id")
		st, err := b.stmt(ctx, sb.String())
		if err != nil {
			return err
		}
		rs, err := st.QueryContext(ctx, args...)
		if err != nil {
			return fmt.Errorf("issue users: %w", err)
		}
		for rs.Next() {
			var id int64
			if err := rs.Scan(&id); err != nil {
				_ = rs.Close()
				return err
			}
			aggs[id].newUsers++
		}
		if err := rs.Close(); err != nil {
			return err
		}
		if err := rs.Err(); err != nil {
			return fmt.Errorf("issue users: %w", err)
		}
	}
	return nil
}

type issueState struct {
	shortID                  int64
	status, title            string
	timesSeen, userCount     int64
	ignoreUntil, ignoreTimes sql.NullInt64
	ignoreUsers              sql.NullInt64
	resolution               sql.NullString
	resolvedIn               sql.NullInt64
}

const counterSet = `times_seen = times_seen + ?, user_count = user_count + ?, last_seen = max(last_seen, ?),
	first_seen = min(first_seen, ?), updated_at = ?`

var (
	updCounters = `UPDATE issues SET ` + counterSet + ` WHERE id = ?`
	updRegress  = `UPDATE issues SET ` + counterSet + `, status = 'unresolved', regressed_at = ?, resolution = NULL,
		resolved_in_release_id = NULL, resolved_at = NULL WHERE id = ?`
	updUnsnooze = `UPDATE issues SET ` + counterSet + `, status = 'unresolved', ignore_until = NULL,
		ignore_until_times_seen = NULL, ignore_until_user_count = NULL WHERE id = ?`
	insActivity = `INSERT INTO activity_log (created_at, actor_type, actor_name, action, target_type, target_id,
		project_id, details) VALUES (?, 'system', ?, ?, 'issue', ?, ?, ?)`
)

func (b *txn) loadStates(ctx context.Context, order []int64) (map[int64]*issueState, error) {
	out := make(map[int64]*issueState, len(order))
	for start := 0; start < len(order); start += idChunk {
		ids := order[start:min(start+idChunk, len(order))]
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		q := `SELECT id, short_id, status, title, times_seen, user_count, ignore_until, ignore_until_times_seen,
			ignore_until_user_count, resolution, resolved_in_release_id FROM issues WHERE id IN (?` +
			strings.Repeat(",?", len(ids)-1) + `)`
		st, err := b.stmt(ctx, q)
		if err != nil {
			return nil, err
		}
		rs, err := st.QueryContext(ctx, args...)
		if err != nil {
			return nil, fmt.Errorf("issue state: %w", err)
		}
		for rs.Next() {
			var id int64
			s := &issueState{}
			if err := rs.Scan(&id, &s.shortID, &s.status, &s.title, &s.timesSeen, &s.userCount, &s.ignoreUntil,
				&s.ignoreTimes, &s.ignoreUsers, &s.resolution, &s.resolvedIn); err != nil {
				_ = rs.Close()
				return nil, err
			}
			out[id] = s
		}
		if err := rs.Close(); err != nil {
			return nil, err
		}
		if err := rs.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (b *txn) updateIssues(ctx context.Context, aggs map[int64]*issueAgg, order []int64) error {
	states, err := b.loadStates(ctx, order)
	if err != nil {
		return err
	}
	at := time.UnixMilli(b.now).UTC()
	for _, id := range order {
		a := aggs[id]
		s := states[id]
		if s == nil {
			return fmt.Errorf("issue %d vanished inside the batch", id)
		}
		counters := []any{a.count, a.newUsers, a.maxOcc, a.minOcc, b.now}
		switch {
		case s.status == "resolved" && errortracker.IsRegression(s.resolution.String, s.resolvedIn.Int64, a.newestRelease, a.anyNoRelease):
			if err := b.exec(ctx, updRegress, append(counters, b.now, id)...); err != nil {
				return fmt.Errorf("regress issue: %w", err)
			}
			details := map[string]any{"previous_status": "resolved", "resolution": s.resolution.String, "event_id": a.lastEventID}
			rel := b.relNames[a.newestRelease]
			if rel != "" {
				details["release"] = rel
			}
			if err := b.activity(ctx, "issue.regress", id, a.project, details); err != nil {
				return err
			}
			b.res.Regressed = append(b.res.Regressed, errortracker.IssueRegressed{IssueID: id, ProjectID: a.project,
				ShortID: s.shortID, Title: s.title, PreviousResolution: s.resolution.String, Release: rel,
				EventID: a.lastEventID, RegressedAt: at})
		case s.status == "ignored":
			reason := errortracker.UnsnoozeReason(errortracker.SnoozeState{Until: s.ignoreUntil.Int64,
				TimesSeen: s.ignoreTimes.Int64, UserCount: s.ignoreUsers.Int64}, b.now, s.timesSeen+a.count, s.userCount+a.newUsers)
			if reason == "" {
				if err := b.exec(ctx, updCounters, append(counters, id)...); err != nil {
					return fmt.Errorf("issue counters: %w", err)
				}
				continue
			}
			if err := b.exec(ctx, updUnsnooze, append(counters, id)...); err != nil {
				return fmt.Errorf("unsnooze issue: %w", err)
			}
			if err := b.activity(ctx, "issue.unsnooze", id, a.project, map[string]any{"previous_status": "ignored", "reason": reason}); err != nil {
				return err
			}
			b.res.Unsnoozed = append(b.res.Unsnoozed, errortracker.IssueUnsnoozed{IssueID: id, ProjectID: a.project,
				ShortID: s.shortID, Title: s.title, Reason: reason, UnsnoozedAt: at})
		default:
			if err := b.exec(ctx, updCounters, append(counters, id)...); err != nil {
				return fmt.Errorf("issue counters: %w", err)
			}
		}
	}
	return nil
}

// activityCreated writes the issue.create rows (actor system "ingest") of the issues this batch created, as
// multi-row inserts in the batch transaction (D18).
func (b *txn) activityCreated(ctx context.Context) error {
	const perRow = 8
	created := b.res.Created
	for start := 0; start < len(created); start += userChunk {
		part := created[start:min(start+userChunk, len(created))]
		var sb strings.Builder
		sb.WriteString(`INSERT INTO activity_log (created_at, actor_type, actor_name, action, target_type, target_id,
			project_id, details) VALUES `)
		args := make([]any, 0, len(part)*perRow)
		for i, c := range part {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?, 'system', ?, 'issue.create', 'issue', ?, ?, ?)`)
			d, err := json.Marshal(map[string]any{"short_id": c.ShortID, "title": c.Title, "level": c.Level,
				"type": c.Type, "event_id": c.EventID})
			if err != nil {
				return err
			}
			args = append(args, b.now, ActorName, c.IssueID, c.ProjectID, string(d))
		}
		if err := b.exec(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("activity issue.create: %w", err)
		}
	}
	return nil
}

func (b *txn) activity(ctx context.Context, action string, issueID, projectID int64, details map[string]any) error {
	d, err := json.Marshal(details)
	if err != nil {
		return err
	}
	if err := b.exec(ctx, insActivity, b.now, ActorName, action, issueID, projectID, string(d)); err != nil {
		return fmt.Errorf("activity %s: %w", action, err)
	}
	return nil
}

func (b *txn) valuesSeen(ctx context.Context, k tagKey, isNew bool) (int64, error) {
	if v, ok := b.st.tagSeen[k]; ok {
		return v, nil
	}
	if v, ok := b.s.tagSeen[k]; ok {
		return v, nil
	}
	if isNew {
		return 0, nil
	}
	row, err := b.queryRow(ctx, `SELECT values_seen FROM issue_tag_keys WHERE issue_id = ? AND key = ?`, k.issue, k.key)
	if err != nil {
		return 0, err
	}
	var v int64
	if err := row.Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("tag cap: %w", err)
	}
	return v, nil
}

func (b *txn) tagValueExists(ctx context.Context, issue int64, key, value string) (bool, error) {
	row, err := b.queryRow(ctx, `SELECT 1 FROM issue_tag_values WHERE issue_id = ? AND key = ? AND value = ?`, issue, key, value)
	if err != nil {
		return false, err
	}
	var one int
	switch err := row.Scan(&one); {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, err
	}
}

func (b *txn) writeTags(ctx context.Context, aggs map[int64]*issueAgg, order []int64, groups []*group) error {
	newIssues := map[int64]bool{}
	for _, g := range groups {
		if g.isNew {
			newIssues[g.issueID] = true
		}
	}
	for _, id := range order {
		a := aggs[id]
		keys := make([]string, 0, len(a.tags))
		for k := range a.tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, key := range keys {
			vals := a.tags[key]
			tk := tagKey{id, key}
			seen, err := b.valuesSeen(ctx, tk, newIssues[id])
			if err != nil {
				return err
			}
			names := make([]string, 0, len(vals))
			for v := range vals {
				names = append(names, v)
			}
			sort.Strings(names)
			if seen+int64(len(names)) > b.s.tagCap {
				// Apply the cap: values already stored keep counting; new ones are admitted while the key
				// has fewer than tagCap values, later ones fold into "(other)".
				admitted := int64(0)
				var other *tagAgg
				kept := names[:0]
				for _, v := range names {
					exists, err := b.tagValueExists(ctx, id, key, v)
					if err != nil {
						return err
					}
					if exists || v == errortracker.OtherTagValue || seen+admitted < b.s.tagCap {
						if !exists && v != errortracker.OtherTagValue {
							admitted++
						}
						kept = append(kept, v)
						continue
					}
					t := vals[v]
					if other == nil {
						other = &tagAgg{first: t.first, last: t.last}
					}
					other.count += t.count
					other.first, other.last = min(other.first, t.first), max(other.last, t.last)
					delete(vals, v)
				}
				names = kept
				if other != nil {
					if o := vals[errortracker.OtherTagValue]; o != nil {
						o.count += other.count
						o.first, o.last = min(o.first, other.first), max(o.last, other.last)
					} else {
						vals[errortracker.OtherTagValue] = other
						names = append(names, errortracker.OtherTagValue)
					}
				}
			}
			var newValues int64
			for _, v := range names {
				t := vals[v]
				row, err := b.queryRow(ctx, `INSERT INTO issue_tag_values (issue_id, key, value, project_id, times_seen, first_seen, last_seen)
					VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen,
					last_seen = max(last_seen, excluded.last_seen) RETURNING times_seen`, id, key, v, a.project, t.count, t.first, t.last)
				if err != nil {
					return err
				}
				var total int64
				if err := row.Scan(&total); err != nil {
					return fmt.Errorf("tag value: %w", err)
				}
				if total == t.count {
					newValues++
				}
			}
			if newValues > 0 {
				err = b.exec(ctx, `INSERT INTO issue_tag_keys (issue_id, key, times_seen, values_seen) VALUES (?, ?, ?, ?)
					ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen, values_seen = values_seen + excluded.values_seen`,
					id, key, a.tagCounts[key], newValues)
			} else {
				// values_seen must stay > 0, so a key with no new value is a plain update (CHECKs run before
				// the upsert's conflict handling).
				err = b.exec(ctx, `UPDATE issue_tag_keys SET times_seen = times_seen + ? WHERE issue_id = ? AND key = ?`,
					a.tagCounts[key], id, key)
			}
			if err != nil {
				return fmt.Errorf("tag key: %w", err)
			}
			b.st.tagSeen[tk] = seen + newValues
		}
	}
	return nil
}

func (b *txn) writeProjectNames(ctx context.Context, rows []*eventRow, groups []*group) error {
	type rp struct{ first, last, newIssues int64 }
	rel := map[pair]*rp{}
	env := map[pair]int64{}
	for _, r := range rows {
		if r.releaseID != 0 {
			k := pair{r.e.ProjectID, r.releaseID}
			x := rel[k]
			if x == nil {
				x = &rp{first: r.e.OccurredAt, last: r.e.OccurredAt}
				rel[k] = x
			}
			x.first, x.last = min(x.first, r.e.OccurredAt), max(x.last, r.e.OccurredAt)
		}
		if r.envID != 0 {
			k := pair{r.e.ProjectID, r.envID}
			if f, ok := env[k]; !ok || r.e.OccurredAt < f {
				env[k] = r.e.OccurredAt
			}
		}
	}
	for _, c := range b.res.Created {
		if c.Release == "" {
			continue
		}
		for id, n := range b.relNames {
			if n == c.Release {
				if x := rel[pair{c.ProjectID, id}]; x != nil {
					x.newIssues++
				}
			}
		}
	}
	relKeys := make([]pair, 0, len(rel))
	for k := range rel {
		relKeys = append(relKeys, k)
	}
	sortPairs(relKeys)
	for _, k := range relKeys {
		x := rel[k]
		if err := b.exec(ctx, `INSERT INTO release_projects (project_id, release_id, first_seen, last_seen, new_issues)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET first_seen = min(first_seen, excluded.first_seen),
			last_seen = max(last_seen, excluded.last_seen), new_issues = new_issues + excluded.new_issues`,
			k.a, k.b, x.first, x.last, x.newIssues); err != nil {
			return fmt.Errorf("release projects: %w", err)
		}
	}
	envKeys := make([]pair, 0, len(env))
	for k := range env {
		if _, ok := b.s.envProjects[k]; !ok {
			envKeys = append(envKeys, k)
		}
	}
	sortPairs(envKeys)
	for _, k := range envKeys {
		if err := b.exec(ctx, `INSERT INTO environment_projects (project_id, environment_id, first_seen) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, k.a, k.b, env[k]); err != nil {
			return fmt.Errorf("environment projects: %w", err)
		}
		b.st.envProjects[k] = struct{}{}
	}
	return nil
}

// assignNextReleases runs workflow.AssignNextRelease once per distinct (project, release) of the batch, in
// release order, so that the oldest new release is the "next" one. Each call is an index probe on the
// partial index issues_in_next_release and touches no row unless issues are waiting.
func (b *txn) assignNextReleases(ctx context.Context, evs []*errortracker.PreparedEvent, relIDs map[string]int64) error {
	seen := map[pair]bool{}
	var keys []pair
	for _, e := range evs {
		if id := relIDs[e.Release]; id != 0 {
			k := pair{e.ProjectID, id}
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].b != keys[j].b {
			return keys[i].b < keys[j].b
		}
		return keys[i].a < keys[j].a
	})
	at := time.UnixMilli(b.now).UTC()
	for _, k := range keys {
		if _, err := workflow.AssignNextRelease(ctx, b.btx, at, activity.SystemActor(ActorName), k.a, k.b, b.relNames[k.b]); err != nil {
			return err
		}
	}
	return nil
}

func sortPairs(p []pair) {
	sort.Slice(p, func(i, j int) bool {
		if p[i].a != p[j].a {
			return p[i].a < p[j].a
		}
		return p[i].b < p[j].b
	})
}

func sortedKeys(m map[int64]int64) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
