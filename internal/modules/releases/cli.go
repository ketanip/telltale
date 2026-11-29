package releases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// The sentry-cli compatible API (task 10.3). sentry-cli sends `Authorization: Bearer <token>`; Telltale
// API tokens (tt_api_...) work as its auth token. Covered commands:
//
//	sentry-cli releases new VERSION [-p PROJECT]     POST /api/0/organizations/{org}/releases/
//	                                                 POST /api/0/projects/{org}/{project}/releases/
//	sentry-cli releases finalize VERSION             PUT  /api/0/organizations/{org}/releases/{version}/
//	sentry-cli releases set-commits VERSION ...      PUT  .../releases/{version}/ (refs / commits ignored),
//	                                                 GET  .../releases/{version}/previous-with-commits/,
//	                                                 GET  /api/0/organizations/{org}/repos/ (always [])
//	sentry-cli releases info / list                  GET  .../releases/{version}/, GET .../releases/
//	sentry-cli releases deploys VERSION new / list   POST|GET .../releases/{version}/deploys/
//	sentry-cli releases delete                       DELETE: refused (releases are never deleted in v1)
//
// Errors are Sentry-shaped: {"detail": "..."}.

// Caller is an authenticated sentry-cli request: the activity actor and the details every entry gets
// (e.g. {"token": {...}} for API tokens, tokens.Principal.TokenDetails).
type Caller struct {
	Actor   activity.Actor
	Details map[string]any
}

// Authentication errors the Authenticator returns.
var (
	ErrUnauthorized = errors.New("releases: authentication required")
	ErrForbidden    = errors.New("releases: not allowed")
)

// Authenticator checks a Bearer token (identity/tokens through wire.go). write is true for every request
// that changes state: the token needs releases:write and, for agent tokens, the D16 trust rules (approval
// agents cannot create releases through sentry-cli; wire answers ErrForbidden). Reads need projects:read.
// It also applies the token's rate limit (return an error wrapping ErrRateLimited for 429).
type Authenticator interface {
	AuthenticateCLI(ctx context.Context, bearer string, write bool) (Caller, error)
}

// ErrRateLimited makes the handler answer 429.
var ErrRateLimited = errors.New("releases: rate limited")

// Orgs resolves the {org} path segment: the organisation slug or one of its old slugs (D17).
// identity.Service.ResolveOrgSlug satisfies it.
type Orgs interface {
	ResolveOrgSlug(ctx context.Context, slug string) (bool, error)
}

// CLIHandler serves the sentry-cli endpoints.
type CLIHandler struct {
	s     *Service
	auth  Authenticator
	orgs  Orgs
	mux   *http.ServeMux
	limit int64
}

// MaxCLIBody is the largest request body accepted (set-commits with many commits stays far below).
const MaxCLIBody = 1 << 20

// NewCLIHandler builds the handler. s must have a Projects port.
func NewCLIHandler(s *Service, auth Authenticator, orgs Orgs) *CLIHandler {
	if s.projects == nil || auth == nil || orgs == nil {
		panic("releases: NewCLIHandler needs Projects, an Authenticator and Orgs")
	}
	h := &CLIHandler{s: s, auth: auth, orgs: orgs, mux: http.NewServeMux(), limit: MaxCLIBody}
	org := "/api/0/organizations/{org}"
	prj := "/api/0/projects/{org}/{project}"
	h.mux.HandleFunc("GET "+org+"/releases/{$}", h.listReleases)
	h.mux.HandleFunc("POST "+org+"/releases/{$}", h.newRelease)
	h.mux.HandleFunc("GET "+org+"/releases/{version}/{$}", h.getRelease)
	h.mux.HandleFunc("PUT "+org+"/releases/{version}/{$}", h.updateRelease)
	h.mux.HandleFunc("DELETE "+org+"/releases/{version}/{$}", h.deleteRelease)
	h.mux.HandleFunc("GET "+org+"/releases/{version}/deploys/{$}", h.listDeploys)
	h.mux.HandleFunc("POST "+org+"/releases/{version}/deploys/{$}", h.newDeploy)
	h.mux.HandleFunc("GET "+org+"/releases/{version}/previous-with-commits/{$}", h.previousWithCommits)
	h.mux.HandleFunc("GET "+org+"/repos/{$}", h.repos)
	h.mux.HandleFunc("GET "+prj+"/releases/{$}", h.listReleases)
	h.mux.HandleFunc("POST "+prj+"/releases/{$}", h.newRelease)
	h.mux.HandleFunc("GET "+prj+"/releases/{version}/{$}", h.getRelease)
	h.mux.HandleFunc("PUT "+prj+"/releases/{version}/{$}", h.updateRelease)
	h.mux.HandleFunc("DELETE "+prj+"/releases/{version}/{$}", h.deleteRelease)
	return h
}

// Patterns are the mux patterns MountCLI registers (method-less, so 405s come from the inner mux).
var Patterns = []string{
	"/api/0/organizations/{org}/releases/",
	"/api/0/organizations/{org}/repos/",
	"/api/0/projects/{org}/{project}/releases/",
}

// MountCLI registers h on mux under prefix ("" for the root).
func MountCLI(mux *http.ServeMux, h http.Handler, prefix string) {
	p := strings.TrimRight(prefix, "/")
	for _, pat := range Patterns {
		if p == "" {
			mux.Handle(pat, h)
		} else {
			mux.Handle(p+pat, http.StripPrefix(p, h))
		}
	}
}

// ServeHTTP implements http.Handler.
func (h *CLIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(w, r)
}

type reqCtx struct {
	caller  Caller
	project *Project // project-scoped routes
}

func detail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"detail": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// begin authenticates, resolves {org} and {project}; false = the response is already written.
func (h *CLIHandler) begin(w http.ResponseWriter, r *http.Request, write bool) (reqCtx, bool) {
	var rc reqCtx
	authz := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(authz, "Bearer ")
	if !ok {
		token, ok = strings.CutPrefix(authz, "bearer ")
	}
	if !ok || strings.TrimSpace(token) == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="telltale"`)
		detail(w, http.StatusUnauthorized, "Authentication credentials were not provided.")
		return rc, false
	}
	c, err := h.auth.AuthenticateCLI(r.Context(), strings.TrimSpace(token), write)
	switch {
	case err == nil:
	case errors.Is(err, ErrRateLimited):
		w.Header().Set("Retry-After", "60")
		detail(w, http.StatusTooManyRequests, "Rate limit exceeded.")
		return rc, false
	case errors.Is(err, ErrForbidden):
		detail(w, http.StatusForbidden, "You do not have permission to perform this action.")
		return rc, false
	default:
		w.Header().Set("WWW-Authenticate", `Bearer realm="telltale"`)
		detail(w, http.StatusUnauthorized, "Invalid token.")
		return rc, false
	}
	rc.caller = c
	if ok, err := h.orgs.ResolveOrgSlug(r.Context(), r.PathValue("org")); err != nil {
		h.s.log.Error("org lookup failed", "err", err)
		detail(w, http.StatusInternalServerError, "Internal error.")
		return rc, false
	} else if !ok {
		detail(w, http.StatusNotFound, "The requested resource does not exist")
		return rc, false
	}
	if slug := r.PathValue("project"); slug != "" {
		p, err := h.s.projects.ProjectBySlug(r.Context(), slug)
		if err != nil {
			detail(w, http.StatusNotFound, "The requested resource does not exist")
			return rc, false
		}
		rc.project = &p
	}
	return rc, true
}

func (h *CLIHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		detail(w, http.StatusNotFound, "The requested resource does not exist")
	case errors.Is(err, ErrInvalid):
		detail(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "releases: invalid request: "))
	default:
		h.s.log.Error("sentry-cli request failed", "err", err)
		detail(w, http.StatusInternalServerError, "Internal error.")
	}
}

func (h *CLIHandler) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, h.limit+1))
	if err != nil || int64(len(body)) > h.limit {
		detail(w, http.StatusRequestEntityTooLarge, "Request body too large.")
		return false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return true
	}
	if err := json.Unmarshal(body, v); err != nil {
		detail(w, http.StatusBadRequest, "Invalid JSON body.")
		return false
	}
	return true
}

// sentryTime accepts RFC 3339 (sentry-cli's format) and Unix seconds.
type sentryTime struct{ t *time.Time }

func (st *sentryTime) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		st.t = nil
		return nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		t = t.UTC()
		st.t = &t
		return nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		t := time.UnixMilli(int64(f * 1000)).UTC()
		st.t = &t
		return nil
	}
	return fmt.Errorf("bad time %q", s)
}

type releaseBody struct {
	Version      string          `json:"version"`
	Ref          *string         `json:"ref"`
	URL          *string         `json:"url"`
	Projects     []string        `json:"projects"`
	DateReleased sentryTime      `json:"dateReleased"`
	DateStarted  sentryTime      `json:"dateStarted"`
	Refs         json.RawMessage `json:"refs"`    // set-commits: accepted, ignored
	Commits      json.RawMessage `json:"commits"` // set-commits: accepted, ignored
}

func (h *CLIHandler) projectIDs(ctx context.Context, rc reqCtx, slugs []string) ([]int64, error) {
	var ids []int64
	if rc.project != nil {
		ids = append(ids, rc.project.ID)
	}
	for _, slug := range slugs {
		p, err := h.s.projects.ProjectBySlug(ctx, slug)
		if err != nil {
			return nil, fmt.Errorf("%w: unknown project %q", ErrInvalid, slug)
		}
		ids = append(ids, p.ID)
	}
	return ids, nil
}

func (h *CLIHandler) newRelease(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, true)
	if !ok {
		return
	}
	var b releaseBody
	if !h.decode(w, r, &b) {
		return
	}
	ids, err := h.projectIDs(r.Context(), rc, b.Projects)
	if err != nil {
		h.fail(w, err)
		return
	}
	if len(ids) == 0 {
		detail(w, http.StatusBadRequest, "projects: This field is required.")
		return
	}
	rel, created, err := h.s.UpsertRelease(r.Context(), rc.caller.Actor, rc.caller.Details, ReleaseInput{Version: b.Version,
		Ref: b.Ref, URL: b.URL, DateReleased: b.DateReleased.t, ProjectIDs: ids})
	if err != nil {
		h.fail(w, err)
		return
	}
	code := http.StatusCreated
	if !created {
		code = http.StatusAlreadyReported // Sentry answers 208 for an existing release
	}
	h.writeRelease(w, r.Context(), code, rel, rc)
}

func (h *CLIHandler) updateRelease(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, true)
	if !ok {
		return
	}
	var b releaseBody
	if !h.decode(w, r, &b) {
		return
	}
	version := r.PathValue("version")
	if _, err := h.s.GetRelease(r.Context(), version, 0); err != nil {
		h.fail(w, err)
		return
	}
	ids, err := h.projectIDs(r.Context(), rc, b.Projects)
	if err != nil {
		h.fail(w, err)
		return
	}
	rel, _, err := h.s.UpsertRelease(r.Context(), rc.caller.Actor, rc.caller.Details, ReleaseInput{Version: version,
		Ref: b.Ref, URL: b.URL, DateReleased: b.DateReleased.t, ProjectIDs: ids})
	if err != nil {
		h.fail(w, err)
		return
	}
	h.writeRelease(w, r.Context(), http.StatusOK, rel, rc)
}

func (h *CLIHandler) getRelease(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, false)
	if !ok {
		return
	}
	var pid int64
	if rc.project != nil {
		pid = rc.project.ID
	}
	rel, err := h.s.GetRelease(r.Context(), r.PathValue("version"), pid)
	if err != nil {
		h.fail(w, err)
		return
	}
	if pid > 0 {
		// Per-project numbers, but every project of the release.
		full, err := h.s.GetRelease(r.Context(), rel.Version, 0)
		if err != nil {
			h.fail(w, err)
			return
		}
		rel.ProjectIDs = full.ProjectIDs
	}
	h.writeRelease(w, r.Context(), http.StatusOK, rel, rc)
}

func (h *CLIHandler) deleteRelease(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, true); !ok {
		return
	}
	detail(w, http.StatusBadRequest, "Releases are never deleted in Telltale.")
}

func (h *CLIHandler) listReleases(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, false)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	query := r.URL.Query().Get("query")
	var rels []Release
	var err error
	pid := int64(0)
	if rc.project != nil {
		pid = rc.project.ID
	} else if p := r.URL.Query().Get("project"); p != "" {
		if id, perr := strconv.ParseInt(p, 10, 64); perr == nil {
			pid = id
		} else if pr, perr := h.s.projects.ProjectBySlug(r.Context(), p); perr == nil {
			pid = pr.ID
		} else {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
	}
	if pid > 0 {
		rels, err = h.s.ListReleases(r.Context(), pid, query, 0, limit)
		if err == nil {
			err = h.s.fillProjects(r.Context(), rels)
		}
	} else {
		rels, err = h.s.ListOrgReleases(r.Context(), query, limit)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]map[string]any, 0, len(rels))
	cache := map[int64]Project{}
	for _, rel := range rels {
		out = append(out, h.releaseJSON(r.Context(), rel, cache))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *CLIHandler) writeRelease(w http.ResponseWriter, ctx context.Context, code int, rel Release, _ reqCtx) {
	writeJSON(w, code, h.releaseJSON(ctx, rel, map[int64]Project{}))
}

func jsTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func strOrNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// releaseJSON is Sentry's release shape (the fields sentry-cli reads, plus the usual extras).
func (h *CLIHandler) releaseJSON(ctx context.Context, rel Release, cache map[int64]Project) map[string]any {
	projects := make([]map[string]any, 0, len(rel.ProjectIDs))
	for _, id := range rel.ProjectIDs {
		p, ok := cache[id]
		if !ok {
			var err error
			if p, err = h.s.projects.ProjectByID(ctx, id); err != nil {
				continue
			}
			cache[id] = p
		}
		projects = append(projects, map[string]any{"id": p.ID, "slug": p.Slug, "name": p.Name})
	}
	var lastDeploy any
	if rel.LastDeploy != nil {
		lastDeploy = deployJSON(*rel.LastDeploy)
	}
	short := rel.Version
	if i := strings.LastIndexByte(short, '@'); i >= 0 && i < len(short)-1 {
		short = short[i+1:]
	}
	return map[string]any{
		"id": rel.ID, "version": rel.Version, "shortVersion": short, "ref": strOrNil(rel.Ref), "url": strOrNil(rel.URL),
		"dateCreated": jsTime(&rel.CreatedAt), "dateReleased": jsTime(rel.DateReleased), "dateStarted": nil,
		"firstEvent": jsTime(rel.FirstSeen), "lastEvent": jsTime(rel.LastSeen), "newGroups": rel.NewIssues,
		"commitCount": 0, "lastCommit": nil, "authors": []any{}, "deployCount": rel.DeployCount, "lastDeploy": lastDeploy,
		"projects": projects, "status": "open", "data": map[string]any{},
	}
}

func deployJSON(d Deploy) map[string]any {
	return map[string]any{"id": strconv.FormatInt(d.ID, 10), "environment": d.Environment, "name": strOrNil(d.Name),
		"url": strOrNil(d.URL), "dateStarted": jsTime(d.DateStarted), "dateFinished": jsTime(&d.DateFinish)}
}

type deployBody struct {
	Environment  string     `json:"environment"`
	Name         string     `json:"name"`
	URL          string     `json:"url"`
	DateStarted  sentryTime `json:"dateStarted"`
	DateFinished sentryTime `json:"dateFinished"`
	Projects     []string   `json:"projects"`
}

func (h *CLIHandler) newDeploy(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.begin(w, r, true)
	if !ok {
		return
	}
	var b deployBody
	if !h.decode(w, r, &b) {
		return
	}
	if strings.TrimSpace(b.Environment) == "" {
		detail(w, http.StatusBadRequest, "environment: This field is required.")
		return
	}
	d, err := h.s.CreateDeploy(r.Context(), rc.caller.Actor, rc.caller.Details, DeployInput{Version: r.PathValue("version"),
		Environment: b.Environment, Name: b.Name, URL: b.URL, DateStarted: b.DateStarted.t, DateFinish: b.DateFinished.t})
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, deployJSON(d))
}

func (h *CLIHandler) listDeploys(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, false); !ok {
		return
	}
	ds, err := h.s.ListDeploys(r.Context(), r.PathValue("version"))
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]map[string]any, 0, len(ds))
	for _, d := range ds {
		out = append(out, deployJSON(d))
	}
	writeJSON(w, http.StatusOK, out)
}

// previousWithCommits: Telltale keeps no commits, so there is never a previous release with commits.
func (h *CLIHandler) previousWithCommits(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// repos: no repository integrations in v1.
func (h *CLIHandler) repos(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.begin(w, r, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}
