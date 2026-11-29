package db

// Schema tests for migrations 0002+ (docs/specs/2026-11-29-schema-design.md).
//
// TestHotQueryPlans fills a migrated database with made-up rows (3 projects, 500 issues, 20,000
// events, activity, tags, usage) and checks EXPLAIN QUERY PLAN for every hot query in the spec: the
// intended index is used, no big table is SCANned, and lists that must come out of an index in order
// do so without a temp B-tree. It runs once before ANALYZE (a new install) and once after (what
// PRAGMA optimize converges to). TestBatchWritePatterns runs the batch writer's statements (spec
// section 6) and checks their results.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/uptrace/bun"
)

const (
	hourMs    = int64(3_600_000)
	dayMs     = 24 * hourMs
	seedStart = int64(1_793_491_200_000) // 2026-11-01T00:00:00Z
)

// userHash is the affected-user key hash of spec section 5.3: the first 8 bytes of
// SHA-256("<kind>:<value>"), big-endian, as a signed 64-bit integer.
func userHash(key string) int64 {
	sum := sha256.Sum256([]byte(key))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

func fingerprint(projectID int64, n int) []byte {
	sum := sha256.Sum256(fmt.Appendf(nil, "fp/%d/%d", projectID, n))
	return sum[:16]
}

func eventID(n int) []byte {
	sum := sha256.Sum256(fmt.Appendf(nil, "event/%d", n))
	return sum[:16]
}

func migrated(t *testing.T) *DB {
	t.Helper()
	d := openTest(t)
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return d
}

func exec(ctx context.Context, tx bun.Tx, q string, args ...any) error {
	_, err := tx.Tx.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", strings.Fields(q)[0:3], err)
	}
	return nil
}

type seedSizes struct {
	projects, issues, events, users, activity int
}

// seed writes made-up data shaped like a real install: one busy project, popularity skewed towards a
// few issues, about a third of events with a user, a mix of issue states.
func seed(t *testing.T, d *DB, n seedSizes) {
	t.Helper()
	ctx := context.Background()
	r := rand.New(rand.NewPCG(1, 2))
	slugs := []string{"web-shop", "billing-api", "mobile-app", "ops-cron"}
	tagKeys := []string{"browser.name", "os.name", "environment", "release", "url", "handled", "level"}
	err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		for p := 1; p <= n.projects; p++ {
			if err := exec(ctx, tx, `INSERT INTO projects (slug, name, platform, created_at, updated_at) VALUES (?, ?, 'python', ?, ?)`,
				slugs[p-1], slugs[p-1], seedStart, seedStart); err != nil {
				return err
			}
			if err := exec(ctx, tx, `INSERT INTO project_keys (project_id, public_key, created_at, updated_at) VALUES (?, ?, ?, ?)`,
				p, fmt.Sprintf("%032x", p*7919), seedStart, seedStart); err != nil {
				return err
			}
		}
		for i := 1; i <= 20; i++ {
			if err := exec(ctx, tx, `INSERT INTO releases (version, created_at) VALUES (?, ?)`, fmt.Sprintf("web-shop@1.%d.0", i), seedStart); err != nil {
				return err
			}
		}
		for _, e := range []string{"production", "staging", "development"} {
			if err := exec(ctx, tx, `INSERT INTO environments (name, created_at) VALUES (?, ?)`, e, seedStart); err != nil {
				return err
			}
		}

		// Issues: project 1 gets 70 %.
		issueProject := make([]int64, n.issues+1)
		for i := 1; i <= n.issues; i++ {
			p := int64(1)
			if x := r.IntN(10); x >= 7 {
				p = int64(2 + x%n.projects%max(n.projects-1, 1))
			}
			issueProject[i] = p
			var short int64
			if err := tx.Tx.QueryRowContext(ctx, `UPDATE projects SET last_short_id = last_short_id + 1 WHERE id = ? RETURNING last_short_id`, p).Scan(&short); err != nil {
				return err
			}
			status, resolution, resolvedAt, ignoreUntil, regressed := "unresolved", any(nil), any(nil), any(nil), any(nil)
			switch x := r.IntN(20); {
			case x < 5:
				status, resolution, resolvedAt = "resolved", "now", seedStart+20*dayMs
			case x < 8:
				status, ignoreUntil = "ignored", seedStart+40*dayMs
			case x < 9:
				regressed = seedStart + 25*dayMs
			}
			var assignee any
			if r.IntN(5) == 0 {
				assignee = int64(1 + r.IntN(5))
			}
			first := seedStart + int64(r.IntN(25))*dayMs
			if err := exec(ctx, tx, `INSERT INTO issues (id, project_id, short_id, type, title, culprit, level, platform,
				status, regressed_at, first_seen, last_seen, resolution, resolved_at, ignore_until, assignee_user_id, updated_at)
				VALUES (?, ?, ?, 'error', ?, ?, 'error', 'python', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				i, p, short, fmt.Sprintf("ValueError: invalid literal for int() with base 10: 'sku-%d'", i),
				fmt.Sprintf("shop/views/cart_%d.py in add_item", i%40), status, regressed, first, first,
				resolution, resolvedAt, ignoreUntil, assignee, first); err != nil {
				return err
			}
			if err := exec(ctx, tx, `INSERT INTO issue_fingerprints (project_id, hash, issue_id, created_at) VALUES (?, ?, ?, ?)`,
				p, fingerprint(p, i), i, first); err != nil {
				return err
			}
		}

		ins, err := tx.Tx.PrepareContext(ctx, `INSERT INTO events (project_id, issue_id, event_id, received_at, occurred_at,
			level, platform, release_id, environment_id, user_hash, handled, title, culprit, payload_size, payload)
			VALUES (?, ?, ?, ?, ?, 'error', 'python', ?, ?, ?, ?, ?, '', ?, ?)`)
		if err != nil {
			return err
		}
		defer ins.Close()
		payload := make([]byte, 600) // stands in for ~2 KiB of zstd-compressed JSON
		type counts struct{ times, users int64 }
		perIssue := map[int]*counts{}
		lastSeen := map[int]int64{}
		for e := 1; e <= n.events; e++ {
			// Zipf-like: a few issues get most events.
			issue := 1 + int(float64(n.issues)*r.Float64()*r.Float64()*r.Float64())
			if issue > n.issues {
				issue = n.issues
			}
			at := seedStart + int64(r.IntN(30*24*3600))*1000
			var uh any
			if r.IntN(3) == 0 {
				uh = userHash(fmt.Sprintf("id:user-%d", r.IntN(n.users)))
			}
			for i := range payload {
				payload[i] = byte(r.Uint32())
			}
			if _, err := ins.ExecContext(ctx, issueProject[issue], issue, eventID(e), at+150, at,
				1+r.IntN(20), 1+r.IntN(3), uh, r.IntN(2), "ValueError: invalid literal", 2048, payload); err != nil {
				return fmt.Errorf("insert event: %w", err)
			}
			c := perIssue[issue]
			if c == nil {
				c = &counts{}
				perIssue[issue] = c
			}
			c.times++
			lastSeen[issue] = max(lastSeen[issue], at)
			if uh != nil {
				res, err := tx.Tx.ExecContext(ctx, `INSERT INTO issue_users (issue_id, user_hash, first_seen) VALUES (?, ?, ?)
					ON CONFLICT DO NOTHING`, issue, uh, at)
				if err != nil {
					return err
				}
				if k, _ := res.RowsAffected(); k == 1 {
					c.users++
				}
			}
			if err := exec(ctx, tx, `INSERT INTO issue_hourly_counts (issue_id, bucket_start, times_seen) VALUES (?, ?, 1)
				ON CONFLICT DO UPDATE SET times_seen = times_seen + 1`, issue, at/hourMs*hourMs); err != nil {
				return err
			}
			for _, k := range tagKeys[:2+r.IntN(len(tagKeys)-1)] {
				v := fmt.Sprintf("%s-%d", k, r.IntN(8))
				if err := exec(ctx, tx, `INSERT INTO issue_tag_values (issue_id, key, value, project_id, times_seen, first_seen, last_seen)
					VALUES (?, ?, ?, ?, 1, ?, ?)
					ON CONFLICT DO UPDATE SET times_seen = times_seen + 1, last_seen = max(last_seen, excluded.last_seen)`,
					issue, k, v, issueProject[issue], at, at); err != nil {
					return err
				}
			}
		}
		for issue, c := range perIssue {
			if err := exec(ctx, tx, `UPDATE issues SET times_seen = ?, user_count = ?, last_seen = max(last_seen, ?) WHERE id = ?`,
				c.times, c.users, lastSeen[issue], issue); err != nil {
				return err
			}
		}
		if err := exec(ctx, tx, `INSERT INTO issue_tag_keys (issue_id, key, times_seen, values_seen)
			SELECT issue_id, key, sum(times_seen), count(*) FROM issue_tag_values GROUP BY issue_id, key`); err != nil {
			return err
		}

		// Activity: mostly people, some agents, some system.
		for a := 1; a <= n.activity; a++ {
			at := seedStart + int64(a)*60_000
			issue := 1 + r.IntN(n.issues)
			actorType, actorID, via, trust := "user", any(int64(1+r.IntN(5))), any("ui"), any(nil)
			switch x := r.IntN(10); {
			case x < 2:
				actorType, actorID, via, trust = "agent", int64(100+r.IntN(3)), "mcp", "approval"
			case x < 3:
				actorType, actorID, via = "system", nil, nil
			}
			action := []string{"issue.resolve", "issue.assign", "issue.comment", "issue.ignore", "issue.claim"}[r.IntN(5)]
			if err := exec(ctx, tx, `INSERT INTO activity_log (created_at, actor_type, actor_id, actor_name, via, trust_level,
				action, target_type, target_id, project_id) VALUES (?, ?, ?, 'someone', ?, ?, ?, 'issue', ?, ?)`,
				at, actorType, actorID, via, trust, action, issue, issueProject[issue]); err != nil {
				return err
			}
		}

		// Usage: 30 days of hourly outcomes per project.
		for p := 1; p <= n.projects; p++ {
			for h := range int64(30 * 24) {
				for _, o := range []string{"kept", "filtered", "rate_limited"} {
					if err := exec(ctx, tx, `INSERT INTO ingest_outcomes (project_id, bucket_start, key_id, category, outcome, quantity)
						VALUES (?, ?, ?, 'error', ?, ?)`, p, seedStart+h*hourMs, p, o, 1+r.IntN(100)); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// bigTables must never be read with a full SCAN by a hot query.
var bigTables = []string{"events", "issues", "activity_log", "issue_tag_values", "issue_tag_keys", "issue_users",
	"issue_fingerprints", "issue_hourly_counts", "ingest_outcomes", "issue_redirects"}

var scanLine = regexp.MustCompile(`^SCAN (\w+)`)

func queryPlan(t *testing.T, conn *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v\n%s", err, q)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// hotQuery is one query of the spec's hot-query table (section 4).
type hotQuery struct {
	name string
	sql  string
	args []any
	// want must appear in some plan line, e.g. "USING INDEX issues_project_status_last_seen".
	want string
	// ordered: the ORDER BY must come from the index (no temp B-tree for ORDER BY).
	ordered bool
	// walk: an unfiltered newest-first list may "SCAN <table> USING INDEX <want>": an ordered index
	// walk that stops after LIMIT rows, not a full scan.
	walk bool
}

func hotQueries() []hotQuery {
	cutoff := seedStart + 15*dayMs
	uh := []any{userHash("id:user-1"), userHash("email:user-1@example.com"), userHash("username:user-1"), userHash("ip:192.0.2.1")}
	return []hotQuery{
		// Ingest and the batch writer.
		{name: "key lookup", want: "INDEX project_keys_public_key",
			sql:  `SELECT id, project_id, is_enabled, rate_limit_count, rate_limit_window_seconds FROM project_keys WHERE public_key = ?`,
			args: []any{fmt.Sprintf("%032x", 7919)}},
		{name: "project settings", want: "USING INTEGER PRIMARY KEY",
			sql:  `SELECT slug, allowed_origins, inbound_filters, daily_cap, spike_sampling, disabled_at FROM projects WHERE id = ?`,
			args: []any{1}},
		{name: "fingerprint to issue", want: "USING PRIMARY KEY",
			sql: `SELECT issue_id FROM issue_fingerprints WHERE project_id = ? AND hash = ?`, args: []any{1, fingerprint(1, 3)}},
		{name: "event dedupe / by id", want: "INDEX events_project_event_id",
			sql: `SELECT id, issue_id FROM events WHERE project_id = ? AND event_id = ?`, args: []any{1, eventID(42)}},
		{name: "issue state before counter update", want: "USING INTEGER PRIMARY KEY",
			sql:  `SELECT id, status, times_seen, user_count, ignore_until, ignore_until_times_seen, ignore_until_user_count, resolution, resolved_in_release_id FROM issues WHERE id IN (?, ?, ?)`,
			args: []any{1, 2, 3}},
		{name: "issue counter update", want: "USING INTEGER PRIMARY KEY",
			sql:  `UPDATE issues SET times_seen = times_seen + ?, user_count = user_count + ?, last_seen = max(last_seen, ?), updated_at = ? WHERE id = ?`,
			args: []any{3, 1, cutoff, cutoff, 7}},
		{name: "short id allocation", want: "USING INTEGER PRIMARY KEY",
			sql: `UPDATE projects SET last_short_id = last_short_id + 1 WHERE id = ? RETURNING last_short_id`, args: []any{1}},
		{name: "release by version", want: "USING COVERING INDEX releases_version",
			sql: `SELECT id FROM releases WHERE version = ?`, args: []any{"web-shop@1.4.0"}},
		{name: "environment by name", want: "USING COVERING INDEX environments_name",
			sql: `SELECT id FROM environments WHERE name = ?`, args: []any{"production"}},
		{name: "tag key cap check", want: "USING PRIMARY KEY",
			sql: `SELECT values_seen FROM issue_tag_keys WHERE issue_id = ? AND key = ?`, args: []any{1, "url"}},

		// Issue lists.
		{name: "issues by last seen", want: "INDEX issues_project_status_last_seen", ordered: true,
			sql: `SELECT id, short_id, title, culprit, level, status, regressed_at, first_seen, last_seen, times_seen, user_count, assignee_user_id
				FROM issues WHERE project_id = ? AND status = ? ORDER BY last_seen DESC, id DESC LIMIT 50`,
			args: []any{1, "unresolved"}},
		{name: "issues by last seen, next page", want: "INDEX issues_project_status_last_seen", ordered: true,
			sql: `SELECT id, short_id, title, last_seen FROM issues WHERE project_id = ? AND status = ? AND (last_seen, id) < (?, ?)
				ORDER BY last_seen DESC, id DESC LIMIT 50`,
			args: []any{1, "unresolved", cutoff, 250}},
		{name: "issues by first seen", want: "INDEX issues_project_status_first_seen", ordered: true,
			sql:  `SELECT id, title, first_seen FROM issues WHERE project_id = ? AND status = ? ORDER BY first_seen DESC, id DESC LIMIT 50`,
			args: []any{1, "unresolved"}},
		{name: "issues by events", want: "INDEX issues_project_status_times_seen", ordered: true,
			sql:  `SELECT id, title, times_seen FROM issues WHERE project_id = ? AND status = ? ORDER BY times_seen DESC, id DESC LIMIT 50`,
			args: []any{1, "unresolved"}},
		{name: "issues by users (sorted after the index range)", want: "INDEX issues_project_status_",
			sql:  `SELECT id, title, user_count FROM issues WHERE project_id = ? AND status = ? ORDER BY user_count DESC, id DESC LIMIT 50`,
			args: []any{1, "unresolved"}},
		{name: "is:regressed", want: "INDEX issues_project_status_last_seen", ordered: true,
			sql:  `SELECT id FROM issues WHERE project_id = ? AND status = 'unresolved' AND regressed_at IS NOT NULL ORDER BY last_seen DESC, id DESC LIMIT 50`,
			args: []any{1}},
		{name: "issues of all projects", want: "INDEX issues_status_last_seen", ordered: true,
			sql:  `SELECT id, project_id, short_id, title, last_seen FROM issues WHERE status = ? ORDER BY last_seen DESC, id DESC LIMIT 50`,
			args: []any{"unresolved"}},
		{name: "assigned to me", want: "INDEX issues_assignee", ordered: true,
			sql:  `SELECT id, project_id, title FROM issues WHERE assignee_user_id = ? AND status = ? ORDER BY last_seen DESC, id DESC LIMIT 50`,
			args: []any{2, "unresolved"}},
		{name: "issue by short id", want: "INDEX issues_project_short_id",
			sql: `SELECT id, status FROM issues WHERE project_id = ? AND short_id = ?`, args: []any{1, 142}},
		{name: "merged short id redirect", want: "USING PRIMARY KEY",
			sql: `SELECT issue_id FROM issue_redirects WHERE project_id = ? AND short_id = ?`, args: []any{1, 142}},
		{name: "list sparklines", want: "USING PRIMARY KEY",
			sql:  `SELECT issue_id, bucket_start, times_seen FROM issue_hourly_counts WHERE issue_id IN (?, ?, ?) AND bucket_start >= ?`,
			args: []any{1, 2, 3, cutoff}},

		// Search.
		{name: "text search", want: "issues_fts VIRTUAL TABLE",
			sql: `SELECT issues.id FROM issues_fts JOIN issues ON issues.id = issues_fts.rowid
				WHERE issues_fts MATCH ? AND issues.project_id = ? AND issues.status = ? ORDER BY issues.last_seen DESC LIMIT 50`,
			args: []any{`"cart_1"`, 1, "unresolved"}},
		{name: "tag search", want: "USING COVERING INDEX issue_tag_values_search",
			sql: `SELECT id, title FROM issues WHERE project_id = ? AND status = ?
				AND id IN (SELECT issue_id FROM issue_tag_values WHERE project_id = ? AND key = ? AND value = ?)
				ORDER BY last_seen DESC, id DESC LIMIT 50`,
			args: []any{1, "unresolved", 1, "browser.name", "browser.name-3"}},

		// Issue page.
		{name: "events of an issue", want: "INDEX events_issue_occurred", ordered: true,
			sql:  `SELECT id, event_id, occurred_at, level, release_id, environment_id, title FROM events WHERE issue_id = ? ORDER BY occurred_at DESC, id DESC LIMIT 50`,
			args: []any{1}},
		{name: "latest event payload", want: "INDEX events_issue_occurred", ordered: true,
			sql: `SELECT payload_format, payload FROM events WHERE issue_id = ? ORDER BY occurred_at DESC, id DESC LIMIT 1`, args: []any{1}},
		{name: "event counts in a window", want: "USING COVERING INDEX events_issue_occurred",
			sql: `SELECT count(*) FROM events WHERE issue_id = ? AND occurred_at >= ?`, args: []any{1, cutoff}},
		{name: "tag facet keys", want: "USING PRIMARY KEY",
			sql: `SELECT key, times_seen, values_seen FROM issue_tag_keys WHERE issue_id = ?`, args: []any{1}},
		{name: "tag facet top values", want: "USING PRIMARY KEY",
			sql:  `SELECT value, times_seen FROM issue_tag_values WHERE issue_id = ? AND key = ? ORDER BY times_seen DESC LIMIT 10`,
			args: []any{1, "browser.name"}},
		{name: "issue graph", want: "USING PRIMARY KEY",
			sql: `SELECT bucket_start, times_seen FROM issue_hourly_counts WHERE issue_id = ? AND bucket_start >= ?`, args: []any{1, cutoff}},
		{name: "issue timeline", want: "INDEX activity_log_target", ordered: true,
			sql:  `SELECT id, created_at, actor_type, actor_name, via, action, details FROM activity_log WHERE target_type = 'issue' AND target_id = ? ORDER BY created_at DESC, id DESC LIMIT 50`,
			args: []any{1}},

		// Activity log (org-wide, D18).
		{name: "activity, newest", want: "INDEX activity_log_created", ordered: true, walk: true,
			sql: `SELECT id, created_at, actor_type, actor_name, action, target_type, target_id FROM activity_log ORDER BY created_at DESC, id DESC LIMIT 50`},
		{name: "activity, date range", want: "INDEX activity_log_created", ordered: true,
			sql:  `SELECT id FROM activity_log WHERE created_at >= ? AND created_at < ? ORDER BY created_at DESC, id DESC LIMIT 50`,
			args: []any{seedStart, seedStart + dayMs}},
		{name: "activity, people / agents / system", want: "INDEX activity_log_actor_type", ordered: true,
			sql:  `SELECT id FROM activity_log WHERE actor_type = ? ORDER BY created_at DESC, id DESC LIMIT 50`,
			args: []any{"agent"}},
		{name: "activity, one actor", want: "INDEX activity_log_actor", ordered: true,
			sql:  `SELECT id FROM activity_log WHERE actor_type = ? AND actor_id = ? ORDER BY created_at DESC, id DESC LIMIT 50`,
			args: []any{"agent", 101}},
		{name: "agent daily budget", want: "USING COVERING INDEX activity_log_actor",
			sql:  `SELECT count(*) FROM activity_log WHERE actor_type = 'agent' AND actor_id = ? AND created_at >= ?`,
			args: []any{101, seedStart}},
		{name: "activity, by action", want: "INDEX activity_log_action", ordered: true,
			sql:  `SELECT id FROM activity_log WHERE action = ? ORDER BY created_at DESC, id DESC LIMIT 50`,
			args: []any{"issue.resolve"}},
		{name: "activity, by project", want: "INDEX activity_log_project", ordered: true,
			sql:  `SELECT id FROM activity_log WHERE project_id = ? ORDER BY created_at DESC, id DESC LIMIT 50`,
			args: []any{2}},

		// Usage view.
		{name: "usage of a project", want: "USING PRIMARY KEY",
			sql: `SELECT bucket_start, category, outcome, sum(quantity) FROM ingest_outcomes WHERE project_id = ? AND bucket_start >= ?
				GROUP BY bucket_start, category, outcome`,
			args: []any{1, cutoff}},
		{name: "usage of the organisation", want: "INDEX ingest_outcomes_bucket",
			sql: `SELECT project_id, outcome, sum(quantity) FROM ingest_outcomes WHERE bucket_start >= ? AND bucket_start < ?
				GROUP BY project_id, outcome`,
			args: []any{seedStart + 29*dayMs, seedStart + 30*dayMs}},

		// Jobs.
		{name: "retention: issues of a project", want: "USING COVERING INDEX issues_project_",
			sql: `SELECT id FROM issues WHERE project_id = ?`, args: []any{1}},
		{name: "retention: old events of an issue", want: "USING COVERING INDEX events_issue_occurred",
			sql: `SELECT id FROM events WHERE issue_id = ? AND occurred_at < ? LIMIT 1000`, args: []any{1, cutoff}},
		{name: "retention: delete chunk", want: "USING INTEGER PRIMARY KEY",
			sql:  `DELETE FROM events WHERE id IN (SELECT id FROM events WHERE issue_id = ? AND occurred_at < ? LIMIT 1000)`,
			args: []any{1, cutoff}},
		{name: "retention: activity", want: "USING COVERING INDEX activity_log_created",
			sql: `SELECT id FROM activity_log WHERE created_at < ? LIMIT 1000`, args: []any{seedStart + dayMs}},
		{name: "retention: hourly counts", want: "USING COVERING INDEX issue_hourly_counts_bucket",
			sql: `SELECT issue_id, bucket_start FROM issue_hourly_counts WHERE bucket_start < ? LIMIT 1000`, args: []any{cutoff}},
		{name: "erasure: events of an end user", want: "INDEX events_user_hash",
			sql: `SELECT id, issue_id FROM events WHERE user_hash IN (?, ?, ?, ?)`, args: uh},
		{name: "erasure: affected-user rows", want: "USING COVERING INDEX issue_users_user_hash",
			sql: `SELECT issue_id, user_hash FROM issue_users WHERE user_hash IN (?, ?, ?, ?)`, args: uh},
		{name: "snooze expiry", want: "INDEX issues_ignore_until",
			sql: `SELECT id FROM issues WHERE ignore_until <= ?`, args: []any{cutoff}},
		{name: "claim lease expiry", want: "INDEX issues_claim_expires",
			sql: `SELECT id FROM issues WHERE claim_expires_at <= ?`, args: []any{cutoff}},
		{name: "resolve in next release", want: "INDEX issues_in_next_release",
			sql:  `SELECT id FROM issues WHERE project_id = ? AND resolution = 'in_next_release' AND resolved_in_release_id IS NULL`,
			args: []any{1}},
		{name: "merge: hashes of an issue", want: "USING COVERING INDEX issue_fingerprints_issue",
			sql: `SELECT project_id, hash FROM issue_fingerprints WHERE issue_id = ?`, args: []any{9}},
	}
}

func TestHotQueryPlans(t *testing.T) {
	d := migrated(t)
	seed(t, d, seedSizes{projects: 3, issues: 500, events: 20_000, users: 2_000, activity: 5_000})

	check := func(t *testing.T) {
		for _, q := range hotQueries() {
			t.Run(q.name, func(t *testing.T) {
				plan := queryPlan(t, d.reader.DB, q.sql, q.args...)
				joined := strings.Join(plan, "\n")
				for _, line := range plan {
					if q.walk && strings.HasPrefix(line, "SCAN ") && strings.Contains(line, " USING INDEX "+strings.TrimPrefix(q.want, "INDEX ")) {
						continue
					}
					if m := scanLine.FindStringSubmatch(line); m != nil && slices.Contains(bigTables, m[1]) {
						t.Errorf("full scan of %s:\n%s", m[1], joined)
					}
				}
				if !strings.Contains(joined, q.want) {
					t.Errorf("plan does not contain %q:\n%s", q.want, joined)
				}
				if q.ordered && strings.Contains(joined, "TEMP B-TREE FOR ORDER BY") {
					t.Errorf("ORDER BY not served by the index:\n%s", joined)
				}
				if testing.Verbose() {
					t.Logf("\n%s", joined)
				}
			})
		}
	}
	t.Run("fresh", check)
	if err := d.Write(context.Background(), func(ctx context.Context, tx bun.Tx) error {
		return exec(ctx, tx, "ANALYZE")
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("analyzed", check)
}

func TestSchemaTables(t *testing.T) {
	d := migrated(t)
	ctx := context.Background()
	rows, err := d.Read().QueryContext(ctx, `SELECT name, type, strict, wr FROM pragma_table_list
		WHERE schema = 'main' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var name, typ string
		var strict, wr int
		if err := rows.Scan(&name, &typ, &strict, &wr); err != nil {
			t.Fatal(err)
		}
		got[name] = fmt.Sprintf("%s strict=%d wr=%d", typ, strict, wr)
	}
	want := map[string]string{
		"meta":                 "table strict=1 wr=1",
		"schema_migrations":    "table strict=1 wr=0",
		"organisation":         "table strict=1 wr=0",
		"projects":             "table strict=1 wr=0",
		"project_keys":         "table strict=1 wr=0",
		"releases":             "table strict=1 wr=0",
		"release_projects":     "table strict=1 wr=1",
		"environments":         "table strict=1 wr=0",
		"environment_projects": "table strict=1 wr=1",
		"issues":               "table strict=1 wr=0",
		"issue_fingerprints":   "table strict=1 wr=1",
		"issue_redirects":      "table strict=1 wr=1",
		"issue_users":          "table strict=1 wr=1",
		"issue_tag_keys":       "table strict=1 wr=1",
		"issue_tag_values":     "table strict=1 wr=1",
		"issue_hourly_counts":  "table strict=1 wr=1",
		"events":               "table strict=1 wr=0",
		"activity_log":         "table strict=1 wr=0",
		"ingest_outcomes":      "table strict=1 wr=1",
		"issues_fts":           "virtual strict=0 wr=0",
		"issues_fts_config":    "shadow strict=0 wr=1",
		"issues_fts_data":      "shadow strict=0 wr=0",
		"issues_fts_docsize":   "shadow strict=0 wr=0",
		"issues_fts_idx":       "shadow strict=0 wr=1",
		// 0009_identity (tasks 5.1, 5.8, 5.9)
		"users":              "table strict=1 wr=0",
		"sessions":           "table strict=1 wr=1",
		"sign_in_challenges": "table strict=1 wr=1",
		"user_totp":          "table strict=1 wr=1",
		"recovery_codes":     "table strict=1 wr=1",
		"sign_in_throttle":   "table strict=1 wr=1",
		"branding_assets":    "table strict=1 wr=0",
		// 0010 tokens, 0011 issue workflow
		"tokens":          "table strict=1 wr=0",
		"issue_comments":  "table strict=1 wr=0",
		"issue_watchers":  "table strict=1 wr=1",
		"ownership_rules": "table strict=1 wr=0",
		// 0012 alerts and notifications (Phase 8)
		"notification_channels":    "table strict=1 wr=0",
		"notification_deliveries":  "table strict=1 wr=0",
		"notification_preferences": "table strict=1 wr=0",
		"alert_rules":              "table strict=1 wr=0",
		"alert_rule_channels":      "table strict=1 wr=1",
		"alert_state":              "table strict=1 wr=1",
		"issue_alert_mutes":        "table strict=1 wr=0",
		// 0013 monitors (Phase 9)
		"monitors":      "table strict=1 wr=0",
		"check_ins":     "table strict=1 wr=0",
		"uptime_hourly": "table strict=1 wr=1",
		// 0014 release health (Phase 10)
		"deploys":               "table strict=1 wr=0",
		"release_health_hourly": "table strict=1 wr=1",
		// 0015 proposals (task 5.6)
		"proposals": "table strict=1 wr=0",
		// 0016 agent workflow (Phase 11)
		"issue_notes":              "table strict=1 wr=0",
		"issue_note_ratings":       "table strict=1 wr=1",
		"issue_fixes":              "table strict=1 wr=0",
		"agent_triggers":           "table strict=1 wr=0",
		"agent_trigger_deliveries": "table strict=1 wr=0",
		// 0017 source maps (Phase 12)
		"artifact_bundles":         "table strict=1 wr=0",
		"artifact_bundle_projects": "table strict=1 wr=1",
		"sourcemap_files":          "table strict=1 wr=0",
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: got %q, want %q", name, got[name], w)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("unexpected table %s (%s): add it to the spec and this test", name, got[name])
		}
	}
	var n int
	if err := d.Read().QueryRowContext(ctx, `SELECT count(*) FROM organisation WHERE id = 1`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("organisation rows = %d, %v", n, err)
	}
}

// TestBatchWritePatterns runs the statements the batch writer (task 3.7) uses, in the documented
// order (spec section 6), and checks what each one reports back.
func TestBatchWritePatterns(t *testing.T) {
	d := migrated(t)
	ctx := context.Background()
	now := seedStart + 10*dayMs
	err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if err := exec(ctx, tx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('web-shop', 'Web shop', ?, ?)`, now, now); err != nil {
			return err
		}
		if err := exec(ctx, tx, `INSERT INTO project_keys (project_id, public_key, created_at, updated_at) VALUES (1, ?, ?, ?)`,
			strings.Repeat("ab", 16), now, now); err != nil {
			return err
		}

		// Release: insert if new, then read the id (cached by the writer afterwards).
		for range 2 {
			if err := exec(ctx, tx, `INSERT INTO releases (version, created_at) VALUES ('web-shop@2.0.0', ?) ON CONFLICT (version) DO NOTHING`, now); err != nil {
				return err
			}
		}
		var releaseID int64
		if err := tx.Tx.QueryRowContext(ctx, `SELECT id FROM releases WHERE version = 'web-shop@2.0.0'`).Scan(&releaseID); err != nil {
			return err
		}

		// New issue: allocate the short id, insert the issue and its fingerprint.
		var short int64
		if err := tx.Tx.QueryRowContext(ctx, `UPDATE projects SET last_short_id = last_short_id + 1 WHERE id = 1 RETURNING last_short_id`).Scan(&short); err != nil {
			return err
		}
		var issueID int64
		if err := tx.Tx.QueryRowContext(ctx, `INSERT INTO issues (project_id, short_id, type, title, culprit, level, platform,
			first_seen, last_seen, first_release_id, updated_at) VALUES (1, ?, 'error', 'KeyError: sku', 'cart.add', 'error', 'python', ?, ?, ?, ?)
			RETURNING id`, short, now, now, releaseID, now).Scan(&issueID); err != nil {
			return err
		}
		if err := exec(ctx, tx, `INSERT INTO issue_fingerprints (project_id, hash, issue_id, created_at) VALUES (1, ?, ?, ?)`,
			fingerprint(1, 1), issueID, now); err != nil {
			return err
		}

		// Events: ON CONFLICT DO NOTHING RETURNING tells which ones are new; a duplicate returns nothing
		// and must not be counted.
		insertEvent := func(n int) (bool, error) {
			rows, err := tx.Tx.QueryContext(ctx, `INSERT INTO events (project_id, issue_id, event_id, received_at, occurred_at, level,
				platform, release_id, user_hash, handled, title, payload_size, payload)
				VALUES (1, ?, ?, ?, ?, 'error', 'python', ?, ?, 1, 'KeyError: sku', 10, x'00')
				ON CONFLICT (project_id, event_id) DO NOTHING RETURNING id`,
				issueID, eventID(n), now, now, releaseID, userHash("id:u1"))
			if err != nil {
				return false, err
			}
			defer rows.Close()
			inserted := rows.Next()
			return inserted, rows.Err()
		}
		for i, want := range []bool{true, true, false} {
			got, err := insertEvent([]int{1, 2, 1}[i])
			if err != nil {
				return err
			}
			if got != want {
				t.Errorf("event insert %d: inserted = %v, want %v", i, got, want)
			}
		}

		// Affected users: rows returned = users new to the issue.
		countReturned := func(q string, args ...any) (int, error) {
			rows, err := tx.Tx.QueryContext(ctx, q, args...)
			if err != nil {
				return 0, err
			}
			defer rows.Close()
			n := 0
			for rows.Next() {
				n++
			}
			return n, rows.Err()
		}
		usersQ := `INSERT INTO issue_users (issue_id, user_hash, first_seen) VALUES (?, ?, ?), (?, ?, ?)
			ON CONFLICT DO NOTHING RETURNING issue_id`
		newUsers, err := countReturned(usersQ, issueID, userHash("id:u1"), now, issueID, userHash("id:u2"), now)
		if err != nil {
			return err
		}
		again, err := countReturned(usersQ, issueID, userHash("id:u1"), now, issueID, userHash("id:u2"), now)
		if err != nil {
			return err
		}
		if newUsers != 2 || again != 0 {
			t.Errorf("new users = %d then %d, want 2 then 0", newUsers, again)
		}

		// Counter update: one statement per distinct issue per batch.
		if err := exec(ctx, tx, `UPDATE issues SET times_seen = times_seen + ?, user_count = user_count + ?,
			last_seen = max(last_seen, ?), updated_at = ? WHERE id = ?`, 2, newUsers, now+1000, now, issueID); err != nil {
			return err
		}

		// Tag values: a returned times_seen equal to this batch's delta means the row is new.
		tagQ := `INSERT INTO issue_tag_values (issue_id, key, value, project_id, times_seen, first_seen, last_seen)
			VALUES (?, 'browser.name', 'Firefox', 1, ?, ?, ?)
			ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen, last_seen = max(last_seen, excluded.last_seen)
			RETURNING times_seen`
		for i, delta := range []int64{2, 3} {
			var total int64
			if err := tx.Tx.QueryRowContext(ctx, tagQ, issueID, delta, now, now).Scan(&total); err != nil {
				return err
			}
			if isNew := total == delta; isNew != (i == 0) {
				t.Errorf("tag upsert %d: total %d, delta %d", i, total, delta)
			}
		}
		if err := exec(ctx, tx, `INSERT INTO issue_tag_keys (issue_id, key, times_seen, values_seen) VALUES (?, 'browser.name', 5, 1)
			ON CONFLICT DO UPDATE SET times_seen = times_seen + excluded.times_seen, values_seen = values_seen + excluded.values_seen`, issueID); err != nil {
			return err
		}

		// Outcomes: insert once per hour, then update in place.
		for range 2 {
			if err := exec(ctx, tx, `INSERT INTO ingest_outcomes (project_id, bucket_start, key_id, category, outcome, reason, quantity)
				VALUES (1, ?, 1, 'error', 'kept', '', 2) ON CONFLICT DO UPDATE SET quantity = quantity + excluded.quantity`, now/hourMs*hourMs); err != nil {
				return err
			}
		}
		var q int64
		if err := tx.Tx.QueryRowContext(ctx, `SELECT quantity FROM ingest_outcomes WHERE project_id = 1`).Scan(&q); err != nil || q != 4 {
			t.Errorf("outcome quantity = %d, %v; want 4", q, err)
		}

		// The counter update must not touch the FTS index; a title change must.
		var hits int
		if err := tx.Tx.QueryRowContext(ctx, `SELECT count(*) FROM issues_fts WHERE issues_fts MATCH '"KeyErr"'`).Scan(&hits); err != nil || hits != 1 {
			t.Errorf("fts hits after insert = %d, %v", hits, err)
		}
		if err := exec(ctx, tx, `UPDATE issues SET title = 'IndexError: list' WHERE id = ?`, issueID); err != nil {
			return err
		}
		for match, want := range map[string]int{`"KeyErr"`: 0, `"ndexErr"`: 1, `"cart.add"`: 1} {
			if err := tx.Tx.QueryRowContext(ctx, `SELECT count(*) FROM issues_fts WHERE issues_fts MATCH ?`, match).Scan(&hits); err != nil || hits != want {
				t.Errorf("fts %s = %d, %v; want %d", match, hits, err, want)
			}
		}
		if err := exec(ctx, tx, `INSERT INTO issues_fts (issues_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
			t.Errorf("fts integrity check: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var times, users int64
	if err := d.Read().QueryRowContext(ctx, `SELECT times_seen, user_count FROM issues WHERE id = 1`).Scan(&times, &users); err != nil {
		t.Fatal(err)
	}
	if times != 2 || users != 2 {
		t.Errorf("issue counters = %d events, %d users; want 2, 2", times, users)
	}

	// Deleting the project cascades to everything below it, the FTS index included.
	err = d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return exec(ctx, tx, `DELETE FROM projects WHERE id = 1`)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"issues", "events", "issue_fingerprints", "issue_users", "issue_tag_values", "issue_tag_keys", "ingest_outcomes", "project_keys"} {
		var n int
		if err := d.Read().QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows after project delete = %d, %v", table, n, err)
		}
	}
	var hits int
	if err := d.Read().QueryRowContext(ctx, `SELECT count(*) FROM issues_fts WHERE issues_fts MATCH '"cart.add"'`).Scan(&hits); err != nil || hits != 0 {
		t.Errorf("fts rows after project delete = %d, %v", hits, err)
	}
}

// TestSchemaChecks: a few constraints that keep the issue state machine and the actor rules honest.
func TestSchemaChecks(t *testing.T) {
	d := migrated(t)
	ctx := context.Background()
	now := seedStart
	if err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		return exec(ctx, tx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('api', 'API', ?, ?)`, now, now)
	}); err != nil {
		t.Fatal(err)
	}
	issue := `INSERT INTO issues (project_id, short_id, type, title, level, platform, first_seen, last_seen, updated_at, %s)
		VALUES (1, %d, 'error', 't', 'error', 'go', 0, 0, 0, %s)`
	activity := `INSERT INTO activity_log (created_at, action, target_type, actor_name, %s) VALUES (0, 'issue.resolve', 'issue', 'n', %s)`
	cases := []struct {
		name string
		sql  string
		ok   bool
	}{
		{"resolved needs a resolution", fmt.Sprintf(issue, "status", 1, "'resolved'"), false},
		{"resolved with resolution", fmt.Sprintf(issue, "status, resolution, resolved_at", 2, "'resolved', 'now', 1"), true},
		{"regressed only when unresolved", fmt.Sprintf(issue, "status, resolution, resolved_at, regressed_at", 3, "'resolved', 'now', 1, 1"), false},
		{"snooze only when ignored", fmt.Sprintf(issue, "ignore_until", 4, "5"), false},
		{"in_release needs the release", fmt.Sprintf(issue, "status, resolution, resolved_at", 5, "'resolved', 'in_release', 1"), false},
		{"claim needs all three fields", fmt.Sprintf(issue, "claimed_by_type, claimed_by_id", 6, "'agent', 3"), false},
		{"unknown status", fmt.Sprintf(issue, "status", 7, "'regressed'"), false},
		{"duplicate short id", fmt.Sprintf(issue, "level", 2, "'error'"), false},
		{"agent needs a trust level", fmt.Sprintf(activity, "actor_type, actor_id, via", "'agent', 1, 'mcp'"), false},
		{"agent with trust level", fmt.Sprintf(activity, "actor_type, actor_id, via, trust_level", "'agent', 1, 'mcp', 'full'"), true},
		{"system has no actor id", fmt.Sprintf(activity, "actor_type, actor_id", "'system', 1"), false},
		{"user needs via", fmt.Sprintf(activity, "actor_type, actor_id", "'user', 1"), false},
		{"bad project slug", `INSERT INTO projects (slug, name, created_at, updated_at) VALUES ('Web Shop', 'x', 0, 0)`, false},
		{"bad public key", `INSERT INTO project_keys (project_id, public_key, created_at, updated_at) VALUES (1, 'ABC', 0, 0)`, false},
		{"second organisation", `INSERT INTO organisation (id, name, slug, created_at, updated_at) VALUES (2, 'x', 'x', 0, 0)`, false},
		{"event id is 16 bytes", `INSERT INTO events (project_id, issue_id, event_id, received_at, occurred_at, level, platform, handled, title, payload_size, payload)
			VALUES (1, 1, x'00', 0, 0, 'error', 'go', 1, 't', 0, x'')`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := d.Write(ctx, func(ctx context.Context, tx bun.Tx) error { return exec(ctx, tx, c.sql) })
			if (err == nil) != c.ok {
				t.Errorf("err = %v, want ok=%v", err, c.ok)
			}
		})
	}
}
