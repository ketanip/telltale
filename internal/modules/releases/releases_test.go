package releases_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/releases"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var t0 = time.Date(2026, 11, 29, 10, 15, 0, 0, time.UTC)

func ctx() context.Context { return context.Background() }

type fakeProjects map[string]releases.Project

func (f fakeProjects) ProjectBySlug(_ context.Context, slug string) (releases.Project, error) {
	if p, ok := f[slug]; ok {
		return p, nil
	}
	return releases.Project{}, releases.ErrNotFound
}

func (f fakeProjects) ProjectByID(_ context.Context, id int64) (releases.Project, error) {
	for _, p := range f {
		if p.ID == id {
			return p, nil
		}
	}
	return releases.Project{}, releases.ErrNotFound
}

type fakeAuth struct{}

func (fakeAuth) AuthenticateCLI(_ context.Context, bearer string, write bool) (releases.Caller, error) {
	switch bearer {
	case "tt_api_writer":
		return releases.Caller{Actor: activity.UserActor(1, "alice", activity.ViaCLI),
			Details: map[string]any{"token": map[string]any{"id": 7, "name": "ci"}}}, nil
	case "tt_api_reader":
		if write {
			return releases.Caller{}, releases.ErrForbidden
		}
		return releases.Caller{Actor: activity.UserActor(1, "alice", activity.ViaCLI)}, nil
	}
	return releases.Caller{}, releases.ErrUnauthorized
}

type fakeOrgs struct{}

func (fakeOrgs) ResolveOrgSlug(_ context.Context, slug string) (bool, error) {
	return slug == "acme" || slug == "old-acme", nil
}

type env struct {
	t   *testing.T
	d   *db.DB
	clk *clock.Fake
	svc *releases.Service
	cli http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	d, err := db.Open(ctx(), filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx()); err != nil {
		t.Fatal(err)
	}
	now := t0.UnixMilli()
	if err := d.Write(ctx(), func(ctx context.Context, tx bun.Tx) error {
		for _, slug := range []string{"web-shop", "billing-api"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO projects (slug, name, created_at, updated_at) VALUES (?, ?, ?, ?)`, slug, slug, now, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, d: d, clk: clock.NewFake(t0)}
	projects := fakeProjects{"web-shop": {ID: 1, Slug: "web-shop", Name: "Web shop"}, "billing-api": {ID: 2, Slug: "billing-api", Name: "Billing API"}}
	e.svc = releases.New(releases.Deps{DB: d, Clock: e.clk, NextRelease: workflow.AssignNextRelease, Projects: projects,
		Logger: slog.New(slog.DiscardHandler)})
	mux := http.NewServeMux()
	releases.MountCLI(mux, releases.NewCLIHandler(e.svc, fakeAuth{}, fakeOrgs{}), "")
	e.cli = mux
	return e
}

func (e *env) int(q string, args ...any) int64 {
	e.t.Helper()
	var n int64
	if err := e.d.Read().QueryRowContext(ctx(), q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (e *env) str(q string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.d.Read().QueryRowContext(ctx(), q, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return s
}

func (e *env) call(method, path, token, body string) (int, any) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.cli.ServeHTTP(w, req)
	var v any
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return w.Code, v
}

func TestSentryCLIReleasesAndDeploys(t *testing.T) {
	e := newEnv(t)
	// Auth and org checks.
	if code, _ := e.call("POST", "/api/0/organizations/acme/releases/", "", `{}`); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := e.call("POST", "/api/0/organizations/acme/releases/", "tt_api_reader", `{"version":"x","projects":["web-shop"]}`); code != 403 {
		t.Fatalf("read token write: %d", code)
	}
	if code, _ := e.call("GET", "/api/0/organizations/nope/releases/", "tt_api_reader", ""); code != 404 {
		t.Fatalf("unknown org: %d", code)
	}

	// sentry-cli releases new -p web-shop web-shop@1.4.2
	code, v := e.call("POST", "/api/0/organizations/acme/releases/", "tt_api_writer",
		`{"version":"web-shop@1.4.2","projects":["web-shop"],"dateStarted":null}`)
	if code != 201 {
		t.Fatalf("new: %d %v", code, v)
	}
	rel := v.(map[string]any)
	if rel["version"] != "web-shop@1.4.2" || rel["shortVersion"] != "1.4.2" || rel["dateReleased"] != nil ||
		rel["projects"].([]any)[0].(map[string]any)["slug"] != "web-shop" {
		t.Fatalf("release %v", rel)
	}
	if got := e.str(`SELECT actor_type || '/' || via || '/' || json_extract(details, '$.token.name') FROM activity_log WHERE action = 'release.create'`); got != "user/cli/ci" {
		t.Fatalf("create activity %s", got)
	}
	// Again (older sentry-cli, project endpoint): 208, adds nothing.
	if code, _ := e.call("POST", "/api/0/projects/old-acme/web-shop/releases/", "tt_api_writer", `{"version":"web-shop@1.4.2"}`); code != 208 {
		t.Fatalf("existing: %d", code)
	}
	// set-commits: accepted, ignored.
	if code, _ := e.call("PUT", "/api/0/organizations/acme/releases/web-shop@1.4.2/", "tt_api_writer",
		`{"refs":[{"repository":"acme/web-shop","commit":"9f8e7d6"}]}`); code != 200 {
		t.Fatalf("set-commits: %d", code)
	}
	if code, v := e.call("GET", "/api/0/organizations/acme/repos/", "tt_api_reader", ""); code != 200 || len(v.([]any)) != 0 {
		t.Fatalf("repos %d %v", code, v)
	}
	// finalize
	code, v = e.call("PUT", "/api/0/organizations/acme/releases/web-shop@1.4.2/", "tt_api_writer",
		`{"projects":["web-shop"],"dateReleased":"2026-11-29T10:20:00.123456Z"}`)
	if code != 200 || v.(map[string]any)["dateReleased"] != "2026-11-29T10:20:00.123Z" {
		t.Fatalf("finalize %d %v", code, v)
	}
	if got := e.str(`SELECT json_extract(details, '$.finalized') FROM activity_log WHERE action = 'release.update' ORDER BY id DESC LIMIT 1`); got != "1" {
		t.Fatalf("finalize activity %s", got)
	}
	// deploys new -e production
	code, v = e.call("POST", "/api/0/organizations/acme/releases/web-shop@1.4.2/deploys/", "tt_api_writer",
		`{"environment":"production","name":"deploy 12"}`)
	if code != 201 || v.(map[string]any)["environment"] != "production" {
		t.Fatalf("deploy %d %v", code, v)
	}
	if code, _ := e.call("POST", "/api/0/organizations/acme/releases/nope/deploys/", "tt_api_writer", `{"environment":"production"}`); code != 404 {
		t.Fatalf("deploy of unknown release: %d", code)
	}
	code, v = e.call("GET", "/api/0/organizations/acme/releases/web-shop@1.4.2/", "tt_api_reader", "")
	rel = v.(map[string]any)
	if code != 200 || rel["deployCount"] != float64(1) || rel["lastDeploy"].(map[string]any)["name"] != "deploy 12" {
		t.Fatalf("info %d %v", code, v)
	}
	// Project got the environment.
	envs, err := e.svc.ListEnvironments(ctx(), 1)
	if err != nil || len(envs) != 1 || envs[0].Name != "production" {
		t.Fatalf("environments %+v %v", envs, err)
	}
	// list, org and project; a version with a slash (sentry-cli percent-encodes it).
	if code, _ := e.call("POST", "/api/0/organizations/acme/releases/", "tt_api_writer", `{"version":"billing/2026.11.29","projects":["billing-api"]}`); code != 201 {
		t.Fatalf("slash version: %d", code)
	}
	if code, v := e.call("GET", "/api/0/organizations/acme/releases/billing%2F2026.11.29/", "tt_api_reader", ""); code != 200 || v.(map[string]any)["version"] != "billing/2026.11.29" {
		t.Fatalf("slash version info %d %v", code, v)
	}
	if code, v := e.call("GET", "/api/0/organizations/acme/releases/", "tt_api_reader", ""); code != 200 || len(v.([]any)) != 2 {
		t.Fatalf("org list %d %v", code, v)
	}
	if code, v := e.call("GET", "/api/0/projects/acme/web-shop/releases/", "tt_api_reader", ""); code != 200 || len(v.([]any)) != 1 {
		t.Fatalf("project list %d %v", code, v)
	}
	if code, _ := e.call("DELETE", "/api/0/organizations/acme/releases/web-shop@1.4.2/", "tt_api_writer", ""); code != 400 {
		t.Fatalf("delete %d", code)
	}
	if code, _ := e.call("POST", "/api/0/organizations/acme/releases/", "tt_api_writer", `{"version":"x\ny","projects":["web-shop"]}`); code != 400 {
		t.Fatalf("bad version %d", code)
	}
}

// sentry-cli releases new for a project with an issue resolved "in next release": the issue gets it.
func TestNextReleaseFromCLI(t *testing.T) {
	e := newEnv(t)
	now := t0.UnixMilli()
	if err := e.d.Write(ctx(), func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO releases (version, created_at) VALUES ('web-shop@1.0', ?)`, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO release_projects (project_id, release_id, first_seen, last_seen) VALUES (1, 1, ?, ?)`, now, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO issues (project_id, short_id, type, title, level, platform, status, resolution,
			resolved_at, first_seen, last_seen, updated_at) VALUES (1, 1, 'error', 'TypeError', 'error', 'javascript', 'resolved',
			'in_next_release', ?, ?, ?, ?)`, now, now, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.call("POST", "/api/0/organizations/acme/releases/", "tt_api_writer", `{"version":"web-shop@1.1","projects":["web-shop"]}`); code != 201 {
		t.Fatal(code)
	}
	if got := e.str(`SELECT r.version FROM issues i JOIN releases r ON r.id = i.resolved_in_release_id`); got != "web-shop@1.1" {
		t.Fatalf("resolved in %s", got)
	}
	if got := e.str(`SELECT actor_type || '/' || via FROM activity_log WHERE action = 'issue.next_release'`); got != "user/cli" {
		t.Fatalf("activity %s", got)
	}
}

func session(sid string, init bool, status string, errors int64, did string, started time.Time) *ingest.SessionItem {
	return &ingest.SessionItem{UnitMeta: ingest.UnitMeta{ProjectID: 1, Received: started},
		Record: ingest.SessionRecord{SID: sid, DID: did, Init: init, Status: status, Errors: errors, Started: started,
			Timestamp: started, Release: "web-shop@2.0.0", Environment: "production"}}
}

func TestReleaseHealthFromSessions(t *testing.T) {
	e := newEnv(t)
	h := e.svc.Sessions()
	start := t0.Add(-5 * time.Minute)
	var units []ingest.WorkUnit
	// 10 sessions of 10 users; JS-style updates: init, then errors on two updates of s1; s2 crashes; s3 exits.
	for i := range 10 {
		units = append(units, session(fmt.Sprintf("%032x", i), true, "ok", 0, fmt.Sprintf("user-%d", i), start))
	}
	units = append(units,
		session(fmt.Sprintf("%032x", 1), false, "ok", 1, "user-1", start),
		session(fmt.Sprintf("%032x", 1), false, "ok", 1, "user-1", start),
		session(fmt.Sprintf("%032x", 2), false, "crashed", 1, "user-2", start),
		session(fmt.Sprintf("%032x", 3), false, "exited", 0, "user-3", start),
	)
	if err := h.HandleUnits(ctx(), units); err != nil {
		t.Fatal(err)
	}
	// The same sid's crash sent again in a later batch is not counted twice; an aggregate adds 20 exited.
	if err := h.HandleUnits(ctx(), []ingest.WorkUnit{
		session(fmt.Sprintf("%032x", 2), false, "crashed", 1, "user-2", start),
		&ingest.SessionAggregateItem{UnitMeta: ingest.UnitMeta{ProjectID: 1}, Buckets: []ingest.SessionAggregateRecord{
			{Started: start, DID: "user-50", Exited: 18, Crashed: 2, Release: "web-shop@2.0.0", Environment: "production"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	hl, series, err := e.svc.ReleaseHealth(ctx(), releases.HealthQuery{ProjectID: 1, Release: "web-shop@2.0.0",
		From: t0.Add(-time.Hour), To: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if hl.Sessions != 30 || hl.Crashed != 3 || hl.Exited != 19 || hl.Errored != 4 || len(series) != 1 {
		t.Fatalf("health %+v series %d", hl, len(series))
	}
	if hl.Users < 10 || hl.Users > 12 || hl.CrashedUsers != 2 {
		t.Fatalf("users %d crashed users %d", hl.Users, hl.CrashedUsers)
	}
	if math.Abs(*hl.CrashFreeSessions-90) > 1e-9 {
		t.Fatalf("crash-free sessions %v", *hl.CrashFreeSessions)
	}
	// Release, environment and project association created.
	if n := e.int(`SELECT count(*) FROM release_projects rp JOIN releases r ON r.id = rp.release_id WHERE r.version = 'web-shop@2.0.0' AND rp.project_id = 1`); n != 1 {
		t.Fatalf("release_projects %d", n)
	}
	if n := e.int(`SELECT count(*) FROM environment_projects`); n != 1 {
		t.Fatalf("environment_projects %d", n)
	}
	// Environment filter and an unknown environment.
	if hl, _, _ := e.svc.ReleaseHealth(ctx(), releases.HealthQuery{ProjectID: 1, Environment: "staging", From: t0.Add(-time.Hour), To: t0.Add(time.Hour)}); hl.Sessions != 0 || hl.CrashFreeSessions != nil {
		t.Fatalf("staging %+v", hl)
	}
}

func TestEnvironmentHide(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.Sessions().HandleUnits(ctx(), []ingest.WorkUnit{session(fmt.Sprintf("%032x", 1), true, "ok", 0, "", t0)}); err != nil {
		t.Fatal(err)
	}
	alice := activity.UserActor(1, "alice", activity.ViaUI)
	if ok, err := e.svc.SetEnvironmentHidden(ctx(), alice, 1, "production", true); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := e.svc.SetEnvironmentHidden(ctx(), alice, 1, "production", true); ok {
		t.Fatal("second hide changed")
	}
	if n := e.int(`SELECT count(*) FROM activity_log WHERE action = 'environment.hide'`); n != 1 {
		t.Fatalf("activity %d", n)
	}
}
