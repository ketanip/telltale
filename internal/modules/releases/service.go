package releases

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
)

// Errors. Callers map them to HTTP/MCP codes.
var (
	ErrNotFound = errors.New("releases: not found")
	ErrInvalid  = errors.New("releases: invalid request")
)

// DB is the database the service needs; *db.DB satisfies it.
type DB interface {
	Write(ctx context.Context, fn func(ctx context.Context, tx bun.Tx) error) error
	Read() bun.IDB
}

// NextRelease is the "resolve in next release" hook (errortracker module): called inside the transaction
// that first associates releaseID with projectID, before release_projects is written. wire.go passes
// workflow.AssignNextRelease. nil = issues resolved in next release only learn their release from events.
type NextRelease func(ctx context.Context, tx bun.IDB, now time.Time, actor activity.Actor, projectID, releaseID int64,
	version string) ([]int64, error)

// Project is what the module needs to know about a project.
type Project struct {
	ID   int64
	Slug string
	Name string
}

// Projects looks projects up (projects module). wire.go adapts *projects.Repository.
type Projects interface {
	ProjectBySlug(ctx context.Context, slug string) (Project, error) // ErrNotFound when unknown
	ProjectByID(ctx context.Context, id int64) (Project, error)
}

// Deps are the Service's ports. DB is required; Projects is required for the sentry-cli handler.
type Deps struct {
	DB          DB
	Clock       clock.Clock
	NextRelease NextRelease
	Projects    Projects
	Logger      *slog.Logger
}

// ActorSessions is the activity actor of changes caused by session items.
const ActorSessions = "ingest"

// Service is the releases module.
type Service struct {
	db       DB
	clock    clock.Clock
	next     NextRelease
	projects Projects
	log      *slog.Logger

	sidMu   sync.Mutex
	sidCur  map[string]uint8
	sidPrev map[string]uint8
}

// New returns the service.
func New(d Deps) *Service {
	if d.DB == nil {
		panic("releases: New needs a DB")
	}
	s := &Service{db: d.DB, clock: d.Clock, next: d.NextRelease, projects: d.Projects, log: d.Logger,
		sidCur: map[string]uint8{}, sidPrev: map[string]uint8{}}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With("component", "releases")
	return s
}

// --- model ---------------------------------------------------------------------------------------------

// Release is a release as one project sees it (first / last seen and new issues are per project).
type Release struct {
	ID           int64
	Version      string
	Ref          string
	URL          string
	DateReleased *time.Time
	CreatedAt    time.Time
	FirstSeen    *time.Time // first event / session / sentry-cli association for the project
	LastSeen     *time.Time
	NewIssues    int64
	DeployCount  int64
	LastDeploy   *Deploy
	ProjectIDs   []int64
}

// Deploy is one deploy of a release to an environment.
type Deploy struct {
	ID          int64
	ReleaseID   int64
	Environment string
	Name        string
	URL         string
	DateStarted *time.Time
	DateFinish  time.Time
}

// Environment is an environment of a project.
type Environment struct {
	ID        int64
	Name      string
	FirstSeen time.Time
	Hidden    bool
}

func msPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64).UTC()
	return &t
}

func timeArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func validVersion(v string) (string, error) {
	v = strings.TrimSpace(v)
	if n := len(v); n < 1 || n > 200 || strings.ContainsAny(v, "\n\r\t") || v == "." || v == ".." || v == "latest" {
		return "", fmt.Errorf("%w: release version must be 1-200 characters without line breaks (not ., .. or latest)", ErrInvalid)
	}
	return v, nil
}

// --- reads ---------------------------------------------------------------------------------------------

const releaseCols = `r.id, r.version, r.ref, r.url, r.date_released, r.created_at`

// ListReleases returns the releases of a project, newest first (by release id: the order Telltale first saw
// them), at most limit (default 100, max 1000), with ids below beforeID when beforeID > 0 (keyset).
func (s *Service) ListReleases(ctx context.Context, projectID int64, query string, beforeID int64, limit int) ([]Release, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	q := `SELECT ` + releaseCols + `, rp.first_seen, rp.last_seen, rp.new_issues FROM release_projects rp
		JOIN releases r ON r.id = rp.release_id WHERE rp.project_id = ?`
	args := []any{projectID}
	if beforeID > 0 {
		q += ` AND rp.release_id < ?`
		args = append(args, beforeID)
	}
	if query = strings.TrimSpace(query); query != "" {
		q += ` AND r.version LIKE ? ESCAPE '\'`
		args = append(args, likePrefix(query))
	}
	q += ` ORDER BY rp.release_id DESC LIMIT ?`
	args = append(args, limit)
	out, err := s.scanReleases(ctx, s.db.Read(), q, args, true)
	if err != nil {
		return nil, err
	}
	return out, s.fillDeploys(ctx, out)
}

// ListOrgReleases is the organisation-wide list (sentry-cli releases list without a project).
func (s *Service) ListOrgReleases(ctx context.Context, query string, limit int) ([]Release, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	q := `SELECT ` + releaseCols + ` FROM releases r`
	var args []any
	if query = strings.TrimSpace(query); query != "" {
		q += ` WHERE r.version LIKE ? ESCAPE '\'`
		args = append(args, likePrefix(query))
	}
	q += ` ORDER BY r.id DESC LIMIT ?`
	args = append(args, limit)
	out, err := s.scanReleases(ctx, s.db.Read(), q, args, false)
	if err != nil {
		return nil, err
	}
	if err := s.fillProjects(ctx, out); err != nil {
		return nil, err
	}
	return out, s.fillDeploys(ctx, out)
}

func likePrefix(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(q) + "%"
}

// GetRelease returns a release by version with its projects and deploys. projectID > 0 adds that project's
// first / last seen and new issues (and ErrNotFound when the project never had it).
func (s *Service) GetRelease(ctx context.Context, version string, projectID int64) (Release, error) {
	return s.getRelease(ctx, s.db.Read(), version, projectID)
}

func (s *Service) getRelease(ctx context.Context, q bun.IDB, version string, projectID int64) (Release, error) {
	var out []Release
	var err error
	if projectID > 0 {
		out, err = s.scanReleases(ctx, q, `SELECT `+releaseCols+`, rp.first_seen, rp.last_seen, rp.new_issues FROM releases r
			JOIN release_projects rp ON rp.release_id = r.id AND rp.project_id = ? WHERE r.version = ?`, []any{projectID, version}, true)
	} else {
		out, err = s.scanReleases(ctx, q, `SELECT `+releaseCols+` FROM releases r WHERE r.version = ?`, []any{version}, false)
	}
	if err != nil {
		return Release{}, err
	}
	if len(out) == 0 {
		return Release{}, ErrNotFound
	}
	if err := s.fillProjectsQ(ctx, q, out); err != nil {
		return Release{}, err
	}
	if err := s.fillDeploysQ(ctx, q, out); err != nil {
		return Release{}, err
	}
	if projectID == 0 {
		// Org view: aggregate the per-project numbers.
		var first, last sql.NullInt64
		if err := q.QueryRowContext(ctx, `SELECT min(first_seen), max(last_seen), COALESCE(sum(new_issues), 0) FROM release_projects
			WHERE release_id = ?`, out[0].ID).Scan(&first, &last, &out[0].NewIssues); err != nil {
			return Release{}, err
		}
		out[0].FirstSeen, out[0].LastSeen = msPtr(first), msPtr(last)
	}
	return out[0], nil
}

func (s *Service) scanReleases(ctx context.Context, q bun.IDB, query string, args []any, perProject bool) ([]Release, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		var r Release
		var ref, url sql.NullString
		var released, first, last sql.NullInt64
		var created int64
		dest := []any{&r.ID, &r.Version, &ref, &url, &released, &created}
		if perProject {
			dest = append(dest, &first, &last, &r.NewIssues)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r.Ref, r.URL, r.DateReleased = ref.String, url.String, msPtr(released)
		r.CreatedAt = time.UnixMilli(created).UTC()
		r.FirstSeen, r.LastSeen = msPtr(first), msPtr(last)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) fillProjects(ctx context.Context, rs []Release) error {
	return s.fillProjectsQ(ctx, s.db.Read(), rs)
}

// fillProjectsQ loads the project ids of each release (index release_projects_release).
func (s *Service) fillProjectsQ(ctx context.Context, q bun.IDB, rs []Release) error {
	for i := range rs {
		rows, err := q.QueryContext(ctx, `SELECT project_id FROM release_projects WHERE release_id = ? ORDER BY project_id`, rs[i].ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			rs[i].ProjectIDs = append(rs[i].ProjectIDs, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) fillDeploys(ctx context.Context, rs []Release) error {
	return s.fillDeploysQ(ctx, s.db.Read(), rs)
}

// fillDeploysQ adds deploy counts and the last deploy (index deploys_release_finished).
func (s *Service) fillDeploysQ(ctx context.Context, q bun.IDB, rs []Release) error {
	for i := range rs {
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM deploys WHERE release_id = ?`, rs[i].ID).Scan(&rs[i].DeployCount); err != nil {
			return err
		}
		if rs[i].DeployCount == 0 {
			continue
		}
		ds, err := listDeploys(ctx, q, rs[i].ID, 1)
		if err != nil {
			return err
		}
		if len(ds) > 0 {
			rs[i].LastDeploy = &ds[0]
		}
	}
	return nil
}

// ListDeploys returns the deploys of a release, newest first.
func (s *Service) ListDeploys(ctx context.Context, version string) ([]Deploy, error) {
	var id int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT id FROM releases WHERE version = ?`, version).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return listDeploys(ctx, s.db.Read(), id, 1000)
}

func listDeploys(ctx context.Context, q bun.IDB, releaseID int64, limit int) ([]Deploy, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.id, d.release_id, e.name, d.name, d.url, d.date_started, d.date_finished
		FROM deploys d JOIN environments e ON e.id = d.environment_id
		WHERE d.release_id = ? ORDER BY d.date_finished DESC, d.id DESC LIMIT ?`, releaseID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deploy
	for rows.Next() {
		var d Deploy
		var name, url sql.NullString
		var started sql.NullInt64
		var fin int64
		if err := rows.Scan(&d.ID, &d.ReleaseID, &d.Environment, &name, &url, &started, &fin); err != nil {
			return nil, err
		}
		d.Name, d.URL, d.DateStarted, d.DateFinish = name.String, url.String, msPtr(started), time.UnixMilli(fin).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListEnvironments returns a project's environments by name (hidden ones too, flagged).
func (s *Service) ListEnvironments(ctx context.Context, projectID int64) ([]Environment, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT e.id, e.name, ep.first_seen, ep.is_hidden FROM environment_projects ep
		JOIN environments e ON e.id = ep.environment_id WHERE ep.project_id = ? ORDER BY e.name`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Environment
	for rows.Next() {
		var e Environment
		var first, hidden int64
		if err := rows.Scan(&e.ID, &e.Name, &first, &hidden); err != nil {
			return nil, err
		}
		e.FirstSeen, e.Hidden = time.UnixMilli(first).UTC(), hidden == 1
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetEnvironmentHidden hides an environment from a project's filters (or shows it again). false = no change.
func (s *Service) SetEnvironmentHidden(ctx context.Context, actor activity.Actor, projectID int64, name string, hidden bool) (bool, error) {
	now := s.clock.Now()
	changed := false
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var envID, cur int64
		err := tx.QueryRowContext(ctx, `SELECT ep.environment_id, ep.is_hidden FROM environment_projects ep
			JOIN environments e ON e.id = ep.environment_id WHERE ep.project_id = ? AND e.name = ?`, projectID, name).Scan(&envID, &cur)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		want := int64(0)
		action := "environment.show"
		if hidden {
			want, action = 1, "environment.hide"
		}
		if cur == want {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE environment_projects SET is_hidden = ? WHERE project_id = ? AND environment_id = ?`,
			want, projectID, envID); err != nil {
			return err
		}
		changed = true
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: action, TargetType: "environment", TargetID: envID,
			ProjectID: projectID, Details: map[string]any{"environment": name}})
	})
	return changed, err
}

// --- writes --------------------------------------------------------------------------------------------

// ReleaseInput creates or updates a release. Nil fields are left as they are on update.
type ReleaseInput struct {
	Version      string
	Ref          *string
	URL          *string
	DateReleased *time.Time // finalize
	ProjectIDs   []int64    // projects to associate (added, never removed)
}

// UpsertRelease creates the release if it does not exist, associates the projects and applies the fields.
// created reports whether the release is new. One activity entry: release.create or release.update (only
// when something changed). details are merged into the entry (e.g. the API token).
func (s *Service) UpsertRelease(ctx context.Context, actor activity.Actor, details map[string]any, in ReleaseInput) (Release, bool, error) {
	v, err := validVersion(in.Version)
	if err != nil {
		return Release{}, false, err
	}
	if in.URL != nil && len(*in.URL) > 2048 {
		return Release{}, false, fmt.Errorf("%w: url too long", ErrInvalid)
	}
	if in.Ref != nil && len(*in.Ref) > 200 {
		return Release{}, false, fmt.Errorf("%w: ref too long", ErrInvalid)
	}
	now := s.clock.Now()
	var out Release
	created := false
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		ms := now.UnixMilli()
		res, err := tx.ExecContext(ctx, `INSERT INTO releases (version, ref, url, date_released, created_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (version) DO NOTHING`, v, nullStrPtr(in.Ref), nullStrPtr(in.URL), timeArg(in.DateReleased), ms)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		created = n == 1
		cur, err := s.getRelease(ctx, tx, v, 0)
		if err != nil {
			return err
		}
		var changed []string
		if !created {
			if in.Ref != nil && *in.Ref != cur.Ref {
				changed = append(changed, "ref")
			}
			if in.URL != nil && *in.URL != cur.URL {
				changed = append(changed, "url")
			}
			if in.DateReleased != nil && (cur.DateReleased == nil || !cur.DateReleased.Equal(in.DateReleased.UTC().Truncate(time.Millisecond))) {
				changed = append(changed, "date_released")
			}
			if len(changed) > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE releases SET ref = COALESCE(?, ref), url = COALESCE(?, url),
					date_released = COALESCE(?, date_released) WHERE id = ?`,
					nullStrPtr(in.Ref), nullStrPtr(in.URL), timeArg(in.DateReleased), cur.ID); err != nil {
					return err
				}
			}
		}
		have := map[int64]bool{}
		for _, p := range cur.ProjectIDs {
			have[p] = true
		}
		var added []int64
		for _, p := range in.ProjectIDs {
			if p > 0 && !have[p] {
				have[p] = true
				added = append(added, p)
			}
		}
		sort.Slice(added, func(i, j int) bool { return added[i] < added[j] })
		for _, p := range added {
			if err := s.associate(ctx, tx, now, actor, p, cur.ID, v, ms, ms); err != nil {
				return err
			}
		}
		if len(added) > 0 && !created {
			changed = append(changed, "projects")
		}
		if created || len(changed) > 0 {
			action := "release.update"
			d := map[string]any{"version": v}
			if created {
				action = "release.create"
			} else {
				d["changed"] = changed
			}
			if len(added) > 0 {
				d["projects_added"] = added
			}
			if in.DateReleased != nil && (created || containsStr(changed, "date_released")) {
				d["finalized"] = true
			}
			for k, val := range details {
				d[k] = val
			}
			proj := int64(0)
			if len(have) == 1 {
				for p := range have {
					proj = p
				}
			}
			if err := activity.Record(ctx, tx, now, actor, activity.Entry{Action: action, TargetType: "release",
				TargetID: cur.ID, ProjectID: proj, Details: d}); err != nil {
				return err
			}
		}
		out, err = s.getRelease(ctx, tx, v, 0)
		return err
	})
	return out, created, err
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func nullStrPtr(p *string) any {
	if p == nil {
		return nil
	}
	return nullStr(strings.TrimSpace(*p))
}

// associate records that projectID has releaseID (first time: the NextRelease hook first).
func (s *Service) associate(ctx context.Context, tx bun.IDB, now time.Time, actor activity.Actor, projectID, releaseID int64,
	version string, first, last int64) error {
	if s.next != nil {
		if _, err := s.next(ctx, tx, now, actor, projectID, releaseID, version); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO release_projects (project_id, release_id, first_seen, last_seen) VALUES (?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET first_seen = min(first_seen, excluded.first_seen), last_seen = max(last_seen, excluded.last_seen)`,
		projectID, releaseID, first, last)
	if err != nil && strings.Contains(err.Error(), "FOREIGN KEY") {
		return fmt.Errorf("%w: project %d", ErrNotFound, projectID)
	}
	return err
}

// DeployInput is one deploy (sentry-cli releases deploys VERSION new).
type DeployInput struct {
	Version     string
	Environment string
	Name        string
	URL         string
	DateStarted *time.Time
	DateFinish  *time.Time // nil = now
}

// CreateDeploy records a deploy of an existing release to an environment (created if new). Projects of
// the release get the environment.
func (s *Service) CreateDeploy(ctx context.Context, actor activity.Actor, details map[string]any, in DeployInput) (Deploy, error) {
	env := strings.TrimSpace(in.Environment)
	if n := len(env); n < 1 || n > 64 || strings.ContainsAny(env, "/\n\r\t") {
		return Deploy{}, fmt.Errorf("%w: environment must be 1-64 characters without / or line breaks", ErrInvalid)
	}
	if len(in.Name) > 200 || len(in.URL) > 2048 {
		return Deploy{}, fmt.Errorf("%w: name or url too long", ErrInvalid)
	}
	now := s.clock.Now()
	fin := now
	if in.DateFinish != nil {
		fin = in.DateFinish.UTC()
	}
	if in.DateStarted != nil && in.DateStarted.After(fin) {
		return Deploy{}, fmt.Errorf("%w: dateStarted is after dateFinished", ErrInvalid)
	}
	var out Deploy
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		ms := now.UnixMilli()
		var relID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM releases WHERE version = ?`, in.Version).Scan(&relID)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		envID, err := environmentID(ctx, tx, env, ms)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO environment_projects (project_id, environment_id, first_seen)
			SELECT project_id, ?, ? FROM release_projects WHERE release_id = ? ON CONFLICT DO NOTHING`, envID, ms, relID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO deploys (release_id, environment_id, name, url, date_started, date_finished,
			created_at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`, relID, envID, nullStr(strings.TrimSpace(in.Name)),
			nullStr(strings.TrimSpace(in.URL)), timeArg(in.DateStarted), fin.UnixMilli(), ms).Scan(&out.ID); err != nil {
			return err
		}
		out = Deploy{ID: out.ID, ReleaseID: relID, Environment: env, Name: strings.TrimSpace(in.Name), URL: strings.TrimSpace(in.URL),
			DateStarted: in.DateStarted, DateFinish: time.UnixMilli(fin.UnixMilli()).UTC()}
		d := map[string]any{"version": in.Version, "environment": env}
		for k, v := range details {
			d[k] = v
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{Action: "deploy.create", TargetType: "release",
			TargetID: relID, Details: d})
	})
	return out, err
}

func environmentID(ctx context.Context, tx bun.IDB, name string, now int64) (int64, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO environments (name, created_at) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`, name, now); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM environments WHERE name = ?`, name).Scan(&id)
	return id, err
}

func releaseID(ctx context.Context, tx bun.IDB, version string, now int64) (int64, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO releases (version, created_at) VALUES (?, ?) ON CONFLICT (version) DO NOTHING`, version, now); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM releases WHERE version = ?`, version).Scan(&id)
	return id, err
}
