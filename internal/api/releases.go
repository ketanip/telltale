package api

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/releases"
)

// Deploy is one deploy of a release to an environment.
type Deploy struct {
	ID          int64      `json:"id"`
	ReleaseID   int64      `json:"release_id"`
	Environment string     `json:"environment"`
	Name        string     `json:"name,omitempty"`
	URL         string     `json:"url,omitempty"`
	DateStarted *time.Time `json:"date_started,omitempty"`
	DateFinish  time.Time  `json:"date_finished"`
}

func deployOut(d releases.Deploy) Deploy {
	return Deploy{ID: d.ID, ReleaseID: d.ReleaseID, Environment: d.Environment, Name: d.Name, URL: d.URL,
		DateStarted: tptr(d.DateStarted), DateFinish: d.DateFinish.UTC()}
}

// ReleaseHealth is release health (sessions) over a time range.
type ReleaseHealth struct {
	Sessions          int64    `json:"sessions"`
	Exited            int64    `json:"exited" doc:"Sessions that ended healthy."`
	Errored           int64    `json:"errored" doc:"Sessions with at least one error (crashed included)."`
	Crashed           int64    `json:"crashed"`
	Abnormal          int64    `json:"abnormal"`
	Unhandled         int64    `json:"unhandled"`
	Users             int64    `json:"users" doc:"Distinct users (approximate)."`
	CrashedUsers      int64    `json:"crashed_users" doc:"Distinct users with a crashed session (approximate)."`
	CrashFreeSessions *float64 `json:"crash_free_sessions,omitempty" doc:"Percent; absent without sessions."`
	CrashFreeUsers    *float64 `json:"crash_free_users,omitempty" doc:"Percent; absent without users."`
}

func healthOut(h releases.Health) ReleaseHealth { return ReleaseHealth(h) }

// ReleaseHealthBucket is one hour of release health.
type ReleaseHealthBucket struct {
	Start time.Time `json:"start"`
	ReleaseHealth
}

// Release is a release as one project (or the organisation) sees it.
type Release struct {
	ID           int64          `json:"id"`
	Version      string         `json:"version"`
	Ref          string         `json:"ref,omitempty"`
	URL          string         `json:"url,omitempty"`
	DateReleased *time.Time     `json:"date_released,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	FirstSeen    *time.Time     `json:"first_seen,omitempty"`
	LastSeen     *time.Time     `json:"last_seen,omitempty"`
	NewIssues    int64          `json:"new_issues"`
	DeployCount  int64          `json:"deploy_count"`
	LastDeploy   *Deploy        `json:"last_deploy,omitempty"`
	ProjectIDs   []int64        `json:"project_ids"`
	Health       *ReleaseHealth `json:"health,omitempty" doc:"Release health of this project over the last 7 days (get-release: health_days). In the org-wide list: of the first project in project_ids."`
}

func releaseOut(r releases.Release) Release {
	o := Release{ID: r.ID, Version: r.Version, Ref: r.Ref, URL: r.URL, DateReleased: tptr(r.DateReleased), CreatedAt: r.CreatedAt.UTC(),
		FirstSeen: tptr(r.FirstSeen), LastSeen: tptr(r.LastSeen), NewIssues: r.NewIssues, DeployCount: r.DeployCount,
		ProjectIDs: idList(r.ProjectIDs)}
	if r.LastDeploy != nil {
		d := deployOut(*r.LastDeploy)
		o.LastDeploy = &d
	}
	return o
}

// Environment is an environment of a project.
type Environment struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	FirstSeen time.Time `json:"first_seen"`
	Hidden    bool      `json:"hidden" doc:"Hidden environments are left out of filters."`
}

type releaseListIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Query   string `query:"query" doc:"Versions starting with this text."`
	Cursor  string `query:"cursor" doc:"next_cursor of the previous page."`
	Limit   int    `query:"limit" minimum:"0" maximum:"1000" doc:"Page size, default 100."`
}

type orgReleaseListIn struct {
	Query string `query:"query" doc:"Versions starting with this text."`
	Limit int    `query:"limit" minimum:"0" maximum:"1000" doc:"Default 100."`
}

type releasesOut struct {
	Body struct {
		Releases   []Release `json:"releases"`
		NextCursor string    `json:"next_cursor,omitempty"`
	}
}

type releaseRefIn struct {
	Project    string `path:"project" doc:"Project id or slug"`
	Version    string `path:"version" doc:"Release version (URL-encode slashes)."`
	HealthDays int    `query:"health_days" minimum:"0" maximum:"90" doc:"Days of release health in the summary, default 7."`
}

type releaseOutBody struct{ Body Release }

type deploysIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Version string `path:"version" doc:"Release version (URL-encode slashes)."`
}

type deploysOut struct {
	Body struct {
		Deploys []Deploy `json:"deploys"`
	}
}

type releaseHealthIn struct {
	Project     string    `path:"project" doc:"Project id or slug"`
	Release     string    `query:"release" doc:"One release version; absent = every release."`
	Environment string    `query:"environment" doc:"One environment; absent = every environment."`
	From        time.Time `query:"from" doc:"Start (RFC 3339); default 24 hours before to."`
	To          time.Time `query:"to" doc:"End, exclusive (RFC 3339); default now."`
}

type releaseHealthOut struct {
	Body struct {
		From   time.Time             `json:"from"`
		To     time.Time             `json:"to"`
		Totals ReleaseHealth         `json:"totals"`
		Series []ReleaseHealthBucket `json:"series" doc:"Hourly buckets; hours without sessions are absent."`
	}
}

type environmentsOut struct {
	Body struct {
		Environments []Environment `json:"environments"`
	}
}

type environmentRefIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Name    string `path:"environment" doc:"Environment name"`
}

type environmentOutBody struct{ Body Environment }

// ---- registration ---------------------------------------------------------------------------------------

func (a *API) registerReleases() {
	t := tagReleases
	pr, pw := tokens.ScopeProjectsRead, tokens.ScopeProjectsWrite
	nf := []int{http.StatusNotFound}
	reg(a, op{id: "list-org-releases", method: http.MethodGet, path: "/releases", tag: t, acc: read(pr),
		summary: "List releases of every project, newest first"}, a.listOrgReleases)
	reg(a, op{id: "list-releases", method: http.MethodGet, path: "/projects/{project}/releases", tag: t, acc: read(pr),
		summary: "List a project's releases, newest first", desc: "Keyset paging with next_cursor.",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.listReleases)
	reg(a, op{id: "get-release", method: http.MethodGet, path: "/projects/{project}/releases/{version}", tag: t, acc: read(pr),
		summary: "Get a release with its latest deploy and a release health summary", errs: nf}, a.getRelease)
	reg(a, op{id: "list-deploys", method: http.MethodGet, path: "/projects/{project}/releases/{version}/deploys", tag: t, acc: read(pr),
		summary: "List the deploys of a release, newest first", errs: nf}, a.listDeploys)
	reg(a, op{id: "query-release-health", method: http.MethodGet, path: "/projects/{project}/release-health", tag: t, acc: read(pr),
		summary: "Release health totals and hourly series",
		desc:    "Sessions, crash-free sessions and users of a project, optionally of one release and environment, in [from, to), at most 90 days.",
		errs:    []int{http.StatusBadRequest, http.StatusNotFound}}, a.queryReleaseHealth)
	reg(a, op{id: "list-environments", method: http.MethodGet, path: "/projects/{project}/environments", tag: t, acc: read(pr),
		summary: "List a project's environments (hidden ones flagged)", errs: nf}, a.listEnvironments)
	reg(a, op{id: "hide-environment", method: http.MethodPost, path: "/projects/{project}/environments/{environment}/hide", tag: t,
		acc: write(pw, "environment.hide"), summary: "Hide an environment from the project's filters", errs: nf}, a.hideEnvironment)
	reg(a, op{id: "unhide-environment", method: http.MethodPost, path: "/projects/{project}/environments/{environment}/unhide", tag: t,
		acc: write(pw, "environment.show"), summary: "Show a hidden environment again", errs: nf}, a.unhideEnvironment)
}

// ---- handlers -------------------------------------------------------------------------------------------

func (a *API) listOrgReleases(ctx context.Context, in *orgReleaseListIn) (*releasesOut, error) {
	rs, err := a.d.Releases.ListOrgReleases(ctx, in.Query, in.Limit)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	to := a.clk.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	out := &releasesOut{}
	out.Body.Releases = make([]Release, 0, len(rs))
	for _, r := range rs {
		o := releaseOut(r)
		if len(o.ProjectIDs) > 0 { // the UI shows the first project; its 7-day health goes with it
			h, _, err := a.d.Releases.ReleaseHealth(ctx, releases.HealthQuery{ProjectID: o.ProjectIDs[0], Release: r.Version,
				From: to.Add(-7 * 24 * time.Hour), To: to})
			if err != nil {
				return nil, a.fail(ctx, err)
			}
			ho := healthOut(h)
			o.Health = &ho
		}
		out.Body.Releases = append(out.Body.Releases, o)
	}
	return out, nil
}

func (a *API) listReleases(ctx context.Context, in *releaseListIn) (*releasesOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	before, err := cursorID(in.Cursor)
	if err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 100
	}
	rs, err := a.d.Releases.ListReleases(ctx, p.ID, in.Query, before, limit)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	to := a.clk.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	out := &releasesOut{}
	out.Body.Releases = make([]Release, 0, len(rs))
	for _, r := range rs {
		o := releaseOut(r)
		// Each release's health over the last 7 days (one indexed read of hourly rows per release).
		h, _, err := a.d.Releases.ReleaseHealth(ctx, releases.HealthQuery{ProjectID: p.ID, Release: r.Version,
			From: to.Add(-7 * 24 * time.Hour), To: to})
		if err != nil {
			return nil, a.fail(ctx, err)
		}
		ho := healthOut(h)
		o.Health = &ho
		out.Body.Releases = append(out.Body.Releases, o)
	}
	if len(rs) == limit {
		out.Body.NextCursor = strconv.FormatInt(rs[len(rs)-1].ID, 10)
	}
	return out, nil
}

func (a *API) getRelease(ctx context.Context, in *releaseRefIn) (*releaseOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	r, err := a.d.Releases.GetRelease(ctx, in.Version, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	days := in.HealthDays
	if days <= 0 {
		days = 7
	}
	to := a.clk.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	h, _, err := a.d.Releases.ReleaseHealth(ctx, releases.HealthQuery{ProjectID: p.ID, Release: r.Version,
		From: to.Add(-time.Duration(days) * 24 * time.Hour), To: to})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	o := releaseOut(r)
	ho := healthOut(h)
	o.Health = &ho
	return &releaseOutBody{Body: o}, nil
}

func (a *API) listDeploys(ctx context.Context, in *deploysIn) (*deploysOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	if _, err := a.d.Releases.GetRelease(ctx, in.Version, p.ID); err != nil { // the project must have the release
		return nil, a.fail(ctx, err)
	}
	ds, err := a.d.Releases.ListDeploys(ctx, in.Version)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &deploysOut{}
	out.Body.Deploys = make([]Deploy, 0, len(ds))
	for _, d := range ds {
		out.Body.Deploys = append(out.Body.Deploys, deployOut(d))
	}
	return out, nil
}

func (a *API) queryReleaseHealth(ctx context.Context, in *releaseHealthIn) (*releaseHealthOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	to, from := in.To, in.From
	if to.IsZero() {
		to = a.clk.Now()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !from.Before(to) || to.Sub(from) > 90*24*time.Hour {
		return nil, problem(http.StatusBadRequest, "invalid_input", "from must be before to, at most 90 days apart")
	}
	h, series, err := a.d.Releases.ReleaseHealth(ctx, releases.HealthQuery{ProjectID: p.ID, Release: in.Release,
		Environment: in.Environment, From: from, To: to})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &releaseHealthOut{}
	out.Body.From, out.Body.To, out.Body.Totals = from.UTC(), to.UTC(), healthOut(h)
	out.Body.Series = make([]ReleaseHealthBucket, 0, len(series))
	for _, b := range series {
		out.Body.Series = append(out.Body.Series, ReleaseHealthBucket{Start: b.Start.UTC(), ReleaseHealth: healthOut(b.Health)})
	}
	return out, nil
}

func (a *API) listEnvironments(ctx context.Context, in *projectRefIn) (*environmentsOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	es, err := a.d.Releases.ListEnvironments(ctx, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &environmentsOut{}
	out.Body.Environments = make([]Environment, 0, len(es))
	for _, e := range es {
		out.Body.Environments = append(out.Body.Environments, Environment{ID: e.ID, Name: e.Name, FirstSeen: e.FirstSeen.UTC(), Hidden: e.Hidden})
	}
	return out, nil
}

func (a *API) setEnvironmentHidden(ctx context.Context, in *environmentRefIn, hidden bool) (*environmentOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	if _, err := a.d.Releases.SetEnvironmentHidden(ctx, callerFrom(ctx).actor(), p.ID, in.Name, hidden); err != nil {
		return nil, a.fail(ctx, err)
	}
	es, err := a.d.Releases.ListEnvironments(ctx, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	for _, e := range es {
		if e.Name == in.Name {
			return &environmentOutBody{Body: Environment{ID: e.ID, Name: e.Name, FirstSeen: e.FirstSeen.UTC(), Hidden: e.Hidden}}, nil
		}
	}
	return nil, problem(http.StatusNotFound, "not_found", "no such environment")
}

func (a *API) hideEnvironment(ctx context.Context, in *environmentRefIn) (*environmentOutBody, error) {
	return a.setEnvironmentHidden(ctx, in, true)
}

func (a *API) unhideEnvironment(ctx context.Context, in *environmentRefIn) (*environmentOutBody, error) {
	return a.setEnvironmentHidden(ctx, in, false)
}
