// Package issuesql is the SQL adapter of alerts.IssueFacts: read-only queries on the errortracker tables
// (issues, issue_tag_values, issue_hourly_counts, issue_watchers, ownership_rules) through the read pool.
// Queries and the indexes they use: docs/specs/2026-11-29-schema-design.md section "Alerts and notifications".
package issuesql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/alerts"
)

// Facts implements alerts.IssueFacts.
type Facts struct{ db bun.IDB }

// New returns the adapter reading through q (db.Read()).
func New(q bun.IDB) *Facts { return &Facts{db: q} }

// Issue implements alerts.IssueFacts (primary key).
func (f *Facts) Issue(ctx context.Context, id int64) (alerts.Issue, error) {
	var i alerts.Issue
	var assignee sql.NullInt64
	var first, last int64
	err := f.db.QueryRowContext(ctx, `SELECT i.id, i.project_id, i.short_id, p.slug, p.name, i.title, i.culprit, i.level, i.status,
		i.assignee_user_id, i.times_seen, i.user_count, i.first_seen, i.last_seen
		FROM issues i JOIN projects p ON p.id = i.project_id WHERE i.id = ?`, id).
		Scan(&i.ID, &i.ProjectID, &i.ShortID, &i.ProjectSlug, &i.ProjectName, &i.Title, &i.Culprit, &i.Level, &i.Status,
			&assignee, &i.TimesSeen, &i.UserCount, &first, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return i, fmt.Errorf("%w: issue %d", alerts.ErrNotFound, id)
	}
	i.AssigneeUserID = assignee.Int64
	i.FirstSeen, i.LastSeen = time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
	return i, err
}

// HasTag implements alerts.IssueFacts (issue_tag_values primary key).
func (f *Facts) HasTag(ctx context.Context, issueID int64, key string, values []string) (bool, error) {
	if len(values) == 0 {
		return true, nil
	}
	args := []any{issueID, key}
	for _, v := range values {
		args = append(args, v)
	}
	var one int
	err := f.db.QueryRowContext(ctx, `SELECT 1 FROM issue_tag_values WHERE issue_id = ? AND key = ? AND value IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(values)), ",")+`) LIMIT 1`, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (f *Facts) ids(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := f.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Watchers implements alerts.IssueFacts (issue_watchers primary key).
func (f *Facts) Watchers(ctx context.Context, issueID int64) ([]int64, error) {
	return f.ids(ctx, `SELECT user_id FROM issue_watchers WHERE issue_id = ?`, issueID)
}

// Owners implements alerts.IssueFacts (ownership_rules_project).
func (f *Facts) Owners(ctx context.Context, projectID int64) ([]int64, error) {
	return f.ids(ctx, `SELECT DISTINCT assignee_user_id FROM ownership_rules WHERE project_id = ?`, projectID)
}

func (f *Facts) counts(ctx context.Context, q string, args ...any) ([]alerts.IssueCount, error) {
	rows, err := f.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alerts.IssueCount
	for rows.Next() {
		var c alerts.IssueCount
		if err := rows.Scan(&c.IssueID, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// FrequentIssues implements alerts.IssueFacts: the unresolved issues seen since the window start come from
// issues_project_status_last_seen, then each one's buckets from the issue_hourly_counts primary key. An issue
// not seen since the window start has no buckets in it, so the last_seen bound loses nothing.
func (f *Facts) FrequentIssues(ctx context.Context, projectID int64, since time.Time, threshold int64) ([]alerts.IssueCount, error) {
	ms := since.UnixMilli()
	return f.counts(ctx, `SELECT i.id, sum(h.times_seen) AS n FROM issues i
		JOIN issue_hourly_counts h ON h.issue_id = i.id AND h.bucket_start >= ?
		WHERE i.project_id = ? AND i.status = 'unresolved' AND i.last_seen >= ?
		GROUP BY i.id HAVING n >= ? LIMIT 1000`, ms, projectID, ms, threshold)
}

// IssuesWithUsers implements alerts.IssueFacts (issues_project_status_last_seen).
func (f *Facts) IssuesWithUsers(ctx context.Context, projectID int64, activeSince time.Time, threshold int64) ([]alerts.IssueCount, error) {
	return f.counts(ctx, `SELECT id, user_count FROM issues WHERE project_id = ? AND status = 'unresolved' AND last_seen >= ?
		AND user_count >= ? LIMIT 1000`, projectID, activeSince.UnixMilli(), threshold)
}
