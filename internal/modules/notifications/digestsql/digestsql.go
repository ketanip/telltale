// Package digestsql is the SQL adapter of notifications.DigestSource: it reads issues, issue_hourly_counts and
// activity_log (read pool only) to build the weekly digest. Queries and the indexes they use are in
// docs/specs/2026-11-29-schema-design.md section "Alerts and notifications".
package digestsql

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/notifications"
)

// IssuePath is the UI path of an issue; %d is issues.id.
const IssuePath = "/issues/%d"

// Source implements notifications.DigestSource.
type Source struct {
	db      bun.IDB
	baseURL string
	top     int
}

// New returns a digest source reading through q (db.Read()). baseURL is config.BaseURL().
func New(q bun.IDB, baseURL string) *Source {
	return &Source{db: q, baseURL: strings.TrimRight(baseURL, "/"), top: 5}
}

type issue struct {
	id, short   int64
	title, slug string
	events      int64
}

func (s *Source) line(i issue) notifications.DigestIssue {
	return notifications.DigestIssue{ShortID: strings.ToUpper(i.slug) + "-" + fmt.Sprint(i.short), Title: i.title,
		Project: i.slug, Events: i.events, URL: s.baseURL + fmt.Sprintf(IssuePath, i.id)}
}

func (s *Source) issues(ctx context.Context, q string, args ...any) ([]issue, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []issue
	for rows.Next() {
		var i issue
		if err := rows.Scan(&i.id, &i.short, &i.title, &i.slug, &i.events); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Summary implements notifications.DigestSource.
func (s *Source) Summary(ctx context.Context, from, to time.Time) (notifications.Digest, error) {
	f, t := from.UnixMilli(), to.UnixMilli()
	var d notifications.Digest
	// New issues: per project on (project_id, status, first_seen); the IN list keeps it an index range.
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM projects`)
	if err != nil {
		return d, err
	}
	var projects []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return d, err
		}
		projects = append(projects, id)
	}
	rows.Close()
	var newest []issue
	for _, p := range projects {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM issues WHERE project_id = ?
			AND status IN ('unresolved', 'resolved', 'ignored') AND first_seen >= ? AND first_seen < ?`, p, f, t).Scan(&n); err != nil {
			return d, err
		}
		d.NewIssues += n
		if n == 0 {
			continue
		}
		list, err := s.issues(ctx, `SELECT i.id, i.short_id, i.title, p.slug, i.times_seen FROM issues i JOIN projects p ON p.id = i.project_id
			WHERE i.project_id = ? AND i.status IN ('unresolved', 'resolved', 'ignored') AND i.first_seen >= ? AND i.first_seen < ?
			ORDER BY i.first_seen DESC LIMIT 10`, p, f, t)
		if err != nil {
			return d, err
		}
		newest = append(newest, list...)
	}
	if len(newest) > 10 {
		newest = newest[:10]
	}
	for _, i := range newest {
		d.New = append(d.New, s.line(i))
	}
	// Regressions: the writer's issue.regress activity rows, on activity_log_action (action, created_at).
	reg, err := s.issues(ctx, `SELECT i.id, i.short_id, i.title, p.slug, i.times_seen FROM issues i JOIN projects p ON p.id = i.project_id
		WHERE i.id IN (SELECT DISTINCT target_id FROM activity_log WHERE action = 'issue.regress'
		AND created_at >= ? AND created_at < ? AND target_id IS NOT NULL) ORDER BY i.last_seen DESC`, f, t)
	if err != nil {
		return d, err
	}
	d.Regressions = len(reg)
	for k, i := range reg {
		if k == 10 {
			break
		}
		d.Regressed = append(d.Regressed, s.line(i))
	}
	// Events and top issues: hourly buckets in the period, on issue_hourly_counts_bucket.
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(times_seen), 0) FROM issue_hourly_counts
		WHERE bucket_start >= ? AND bucket_start < ?`, f, t).Scan(&d.Events); err != nil {
		return d, err
	}
	top, err := s.issues(ctx, `SELECT i.id, i.short_id, i.title, p.slug, h.n FROM
		(SELECT issue_id, sum(times_seen) AS n FROM issue_hourly_counts WHERE bucket_start >= ? AND bucket_start < ?
		 GROUP BY issue_id ORDER BY n DESC LIMIT ?) h
		JOIN issues i ON i.id = h.issue_id JOIN projects p ON p.id = i.project_id ORDER BY h.n DESC`, f, t, s.top)
	if err != nil {
		return d, err
	}
	for _, i := range top {
		d.Top = append(d.Top, s.line(i))
	}
	return d, nil
}

// Assigned implements notifications.DigestSource, on issues_assignee (assignee_user_id, status, last_seen).
func (s *Source) Assigned(ctx context.Context, userID int64, limit int) ([]notifications.DigestIssue, int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM issues WHERE assignee_user_id = ? AND status = 'unresolved'`,
		userID).Scan(&n); err != nil {
		return nil, 0, err
	}
	if n == 0 {
		return nil, 0, nil
	}
	list, err := s.issues(ctx, `SELECT i.id, i.short_id, i.title, p.slug, i.times_seen FROM issues i JOIN projects p ON p.id = i.project_id
		WHERE i.assignee_user_id = ? AND i.status = 'unresolved' ORDER BY i.last_seen DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, 0, err
	}
	out := make([]notifications.DigestIssue, 0, len(list))
	for _, i := range list {
		out = append(out, s.line(i))
	}
	return out, n, nil
}
