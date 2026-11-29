package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// assignNextRelease gives the project's issues resolved "in next release" (still waiting) the release
// releaseID, when that release is new to the project and newer than every release the project already
// has. It must run BEFORE the (project, release) row is written to release_projects: the NOT EXISTS is
// what tells a newly seen release from one the project already had. Served by the partial index
// issues_in_next_release; the subquery is a primary-key range probe on release_projects.
const assignNextReleaseSQL = `UPDATE issues SET resolved_in_release_id = ?, updated_at = ?
	WHERE project_id = ? AND resolution = 'in_next_release' AND resolved_in_release_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM release_projects WHERE project_id = ? AND release_id >= ?)
	RETURNING id`

// AssignNextRelease implements "resolve in next release" (schema spec 3.4): when a release appears for a
// project for the first time and it is the project's newest release, every issue of the project resolved
// in next release that is still waiting gets resolved_in_release_id = that release, and one activity entry
// (action issue.next_release, the given actor) per issue. From then on an event in that release or a newer
// one regresses the issue (errortracker.IsRegression).
//
// Call it inside the transaction that records the (project, release) association, before inserting the
// release_projects row. The batch writer calls it for releases seen in events; the releases module (through
// its NextRelease port) for releases created by sentry-cli or first seen in sessions. It returns the ids of
// the issues it changed.
func AssignNextRelease(ctx context.Context, tx bun.IDB, now time.Time, actor activity.Actor, projectID, releaseID int64, version string) ([]int64, error) {
	if projectID <= 0 || releaseID <= 0 {
		return nil, nil
	}
	ms := now.UnixMilli()
	rows, err := tx.QueryContext(ctx, assignNextReleaseSQL, releaseID, ms, projectID, projectID, releaseID)
	if err != nil {
		return nil, fmt.Errorf("assign next release: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := activity.Record(ctx, tx, now, actor, activity.Entry{Action: "issue.next_release", TargetType: "issue",
			TargetID: id, ProjectID: projectID, Details: map[string]any{"resolution": ResolveInNextRelease, "release": version}}); err != nil {
			return nil, err
		}
	}
	return ids, nil
}
