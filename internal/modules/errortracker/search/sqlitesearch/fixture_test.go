package sqlitesearch

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

const (
	hour = int64(3_600_000)
	day  = 24 * hour
	t0   = int64(1_793_491_200_000) // 2026-11-01T00:00:00Z
	now  = t0 + 30*day              // 2026-12-01T00:00:00Z, the fake clock
)

func openDB(t *testing.T) *db.DB {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return d
}

func write(t *testing.T, d *db.DB, fn func(ctx context.Context, tx bun.Tx) error) {
	t.Helper()
	if err := d.Write(context.Background(), fn); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func exec(ctx context.Context, tx bun.Tx, q string, args ...any) error {
	if _, err := tx.Tx.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("%.60s: %w", q, err)
	}
	return nil
}

type tagRow struct {
	key, value string
	n          int64
}

type fixtureIssue struct {
	id, project        int64
	title, culprit     string
	level, status      string
	regressed, snoozed bool
	assignee           int64
	first, last        int64
	times, users       int64
	tags               []tagRow
}

// The small, exact fixture: made-up issues whose expected matches are worked out by hand in
// search_test.go. Projects: 1 web-shop, 2 billing-api.
var fixture = []fixtureIssue{
	{id: 1, project: 1, title: "TypeError: cannot read property 'id' of undefined", culprit: "app/cart.js in addItem",
		level: "error", status: "unresolved", assignee: 7, first: t0 + day, last: t0 + 29*day, times: 500, users: 40,
		tags: []tagRow{{"browser.name", "Chrome", 300}, {"browser.name", "Firefox", 200},
			{"release", "web-shop@1.0.0", 500}, {"environment", "production", 500}}},
	{id: 2, project: 1, title: "ValueError: invalid literal for int()", culprit: "shop/views.py in checkout",
		level: "warning", status: "resolved", first: t0 + 2*day, last: t0 + 10*day, times: 50, users: 5,
		tags: []tagRow{{"browser.name", "Safari", 50}, {"release", "web-shop@1.1.0", 50}, {"environment", "staging", 50}}},
	{id: 3, project: 1, title: "KeyError: 'sku'", culprit: "shop/cart_1.py in add_item",
		level: "error", status: "unresolved", regressed: true, assignee: 8, first: t0 + 3*day, last: now - 2*hour,
		times: 120, users: 12,
		tags: []tagRow{{"browser.name", "Chrome", 120}, {"release", "web-shop@1.1.0", 120}, {"environment", "production", 120}}},
	{id: 4, project: 1, title: "ZeroDivisionError: division by zero", culprit: "billing/tax.py in rate",
		level: "fatal", status: "ignored", snoozed: true, first: t0 + 5*day, last: t0 + 20*day, times: 10, users: 0,
		tags: []tagRow{{"environment", "production", 10}}},
	{id: 5, project: 1, title: "Timeout: db", culprit: "db/pool.go in Get",
		level: "error", status: "ignored", first: t0 + 6*day, last: t0 + 6*day, times: 1, users: 1,
		tags: []tagRow{{"environment", "production", 1}}},
	{id: 6, project: 2, title: "TypeError: x is not a function", culprit: "billing/ui.js in pay",
		level: "error", status: "unresolved", assignee: 7, first: t0 + 7*day, last: t0 + 28*day, times: 2000, users: 300,
		tags: []tagRow{{"browser.name", "Chrome", 2000}, {"release", "billing@2.0.0", 2000}, {"environment", "production", 2000}}},
	{id: 7, project: 2, title: "OOM", culprit: "worker",
		level: "info", status: "unresolved", first: now - 12*hour, last: now - hour, times: 3, users: 1,
		tags: []tagRow{{"environment", "staging", 3}}},
}

func insertProjects(ctx context.Context, tx bun.Tx, slugs ...string) error {
	for _, s := range slugs {
		if err := exec(ctx, tx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES (?, ?, ?, ?)`,
			s, s, t0, t0); err != nil {
			return err
		}
	}
	return nil
}

func insertIssue(ctx context.Context, tx bun.Tx, is fixtureIssue) error {
	var short int64
	if err := tx.Tx.QueryRowContext(ctx, `UPDATE projects SET last_short_id = last_short_id + 1 WHERE id = ?
		RETURNING last_short_id`, is.project).Scan(&short); err != nil {
		return err
	}
	var resolution, resolvedAt, regressedAt, ignoreUntil, assignee any
	if is.status == "resolved" {
		resolution, resolvedAt = "now", is.last+hour
	}
	if is.regressed {
		regressedAt = is.last
	}
	if is.snoozed {
		ignoreUntil = now + 10*day
	}
	if is.assignee != 0 {
		assignee = is.assignee
	}
	if err := exec(ctx, tx, `INSERT INTO issues (id, project_id, short_id, type, title, culprit, level, platform,
		status, regressed_at, first_seen, last_seen, times_seen, user_count, resolution, resolved_at, ignore_until,
		assignee_user_id, updated_at) VALUES (?, ?, ?, 'error', ?, ?, ?, 'python', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		is.id, is.project, short, is.title, is.culprit, is.level, is.status, regressedAt, is.first, is.last,
		is.times, is.users, resolution, resolvedAt, ignoreUntil, assignee, is.last); err != nil {
		return err
	}
	for _, tg := range is.tags {
		if err := exec(ctx, tx, `INSERT INTO issue_tag_values (issue_id, key, value, project_id, times_seen, first_seen,
			last_seen) VALUES (?, ?, ?, ?, ?, ?, ?)`, is.id, tg.key, tg.value, is.project, tg.n, is.first, is.last); err != nil {
			return err
		}
	}
	return nil
}

// fixtureSearcher is a searcher over the small fixture with the clock at now.
func fixtureSearcher(t *testing.T) (*Searcher, *db.DB) {
	t.Helper()
	d := openDB(t)
	write(t, d, func(ctx context.Context, tx bun.Tx) error {
		if err := insertProjects(ctx, tx, "web-shop", "billing-api"); err != nil {
			return err
		}
		for _, is := range fixture {
			if err := insertIssue(ctx, tx, is); err != nil {
				return err
			}
		}
		return nil
	})
	return newSearcher(d.Read(), clock.NewFake(time.UnixMilli(now).UTC())), d
}

// bigSearcher seeds made-up data shaped like a real install for the plan tests: 3 projects (one busy),
// n issues with a mix of states, words and 4–7 tags each.
func bigSearcher(t *testing.T, n int) (*Searcher, *db.DB) {
	t.Helper()
	d := openDB(t)
	r := rand.New(rand.NewPCG(4, 4))
	words := []string{"TypeError", "ValueError", "KeyError", "Timeout", "ConnectionReset", "IndexError"}
	levels := []string{"error", "error", "error", "warning", "fatal", "info"}
	write(t, d, func(ctx context.Context, tx bun.Tx) error {
		if err := insertProjects(ctx, tx, "web-shop", "billing-api", "mobile-app"); err != nil {
			return err
		}
		for i := 1; i <= n; i++ {
			p := int64(1)
			if x := r.IntN(10); x >= 6 {
				p = int64(2 + x%2)
			}
			first := t0 + int64(r.IntN(29*24))*hour
			last := first + int64(r.IntN(24*20))*hour
			is := fixtureIssue{id: int64(i), project: p,
				title:   fmt.Sprintf("%s: bad value in item %d", words[r.IntN(len(words))], i),
				culprit: fmt.Sprintf("shop/views/cart_%d.py in add_item", i%50),
				level:   levels[r.IntN(len(levels))], status: "unresolved",
				first: first, last: last, times: 1 + int64(r.IntN(5000)), users: int64(r.IntN(300))}
			switch x := r.IntN(20); {
			case x < 6:
				is.status = "resolved"
			case x < 9:
				is.status, is.snoozed = "ignored", x == 8
			case x < 10:
				is.regressed = true
			}
			if r.IntN(5) == 0 {
				is.assignee = int64(1 + r.IntN(6))
			}
			is.tags = []tagRow{
				{"environment", []string{"production", "staging"}[r.IntN(2)], is.times},
				{"release", fmt.Sprintf("web-shop@1.%d.0", r.IntN(30)), is.times},
				{"browser.name", []string{"Chrome", "Firefox", "Safari", "Edge"}[r.IntN(4)], is.times},
				{"os.name", []string{"Windows", "macOS", "Linux", "Android", "iOS"}[r.IntN(5)], is.times},
			}
			for k := 0; k < r.IntN(4); k++ {
				is.tags = append(is.tags, tagRow{"url", fmt.Sprintf("https://shop.example/p/%d", r.IntN(200)), 1 + int64(k)})
			}
			if err := insertIssue(ctx, tx, dedupeTags(is)); err != nil {
				return err
			}
		}
		return nil
	})
	return newSearcher(d.Read(), clock.NewFake(time.UnixMilli(now).UTC())), d
}

func dedupeTags(is fixtureIssue) fixtureIssue {
	seen := map[[2]string]bool{}
	var out []tagRow
	for _, tg := range is.tags {
		k := [2]string{tg.key, tg.value}
		if !seen[k] {
			seen[k] = true
			out = append(out, tg)
		}
	}
	is.tags = out
	return is
}
