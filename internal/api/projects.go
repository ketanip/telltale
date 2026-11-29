package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/projects"
)

// Project is a project with its settings and issue stats.
type Project struct {
	ID             int64           `json:"id"`
	Slug           string          `json:"slug"`
	Name           string          `json:"name"`
	Platform       string          `json:"platform"`
	AllowedOrigins []string        `json:"allowed_origins" doc:"CORS origins for browser SDKs; [\"*\"] allows all."`
	InboundFilters json.RawMessage `json:"inbound_filters" doc:"Inbound filter settings (JSON object)."`
	DailyCap       *int64          `json:"daily_cap,omitempty" doc:"Events accepted per day; absent = no cap."`
	SpikeSampling  bool            `json:"spike_sampling"`
	Disabled       bool            `json:"disabled"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	Unresolved     int64           `json:"unresolved_issues"`
	LastSeen       *time.Time      `json:"last_seen,omitempty" doc:"Newest last-seen time of its issues."`
}

func projectOut(p projects.Project) Project {
	o := p.AllowedOrigins
	if o == nil {
		o = []string{}
	}
	f := p.InboundFilters
	if len(f) == 0 {
		f = json.RawMessage(`{}`)
	}
	return Project{ID: p.ID, Slug: p.Slug, Name: p.Name, Platform: p.Platform, AllowedOrigins: o, InboundFilters: f,
		DailyCap: p.DailyCap, SpikeSampling: p.SpikeSampling, Disabled: p.DisabledAt != nil,
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC()}
}

// Key is a DSN key of a project.
type Key struct {
	ID                     int64     `json:"id"`
	ProjectID              int64     `json:"project_id"`
	Label                  string    `json:"label"`
	PublicKey              string    `json:"public_key"`
	DSN                    string    `json:"dsn"`
	Enabled                bool      `json:"enabled"`
	RateLimitCount         *int64    `json:"rate_limit_count,omitempty"`
	RateLimitWindowSeconds *int64    `json:"rate_limit_window_seconds,omitempty"`
	CreatedAt              time.Time `json:"created_at"`
}

func (a *API) keyOut(k projects.Key) (Key, error) {
	dsn, err := a.d.DSN(k.PublicKey, k.ProjectID)
	if err != nil {
		return Key{}, err
	}
	out := Key{ID: k.ID, ProjectID: k.ProjectID, Label: k.Label, PublicKey: k.PublicKey, DSN: dsn, Enabled: k.Enabled,
		RateLimitCount: k.RateLimitCount, CreatedAt: k.CreatedAt.UTC()}
	if k.RateLimitWindow != nil {
		s := int64(*k.RateLimitWindow / time.Second)
		out.RateLimitWindowSeconds = &s
	}
	return out, nil
}

// OwnershipRule assigns new issues of a project to a person by file path or URL pattern.
type OwnershipRule struct {
	ID             int64  `json:"id"`
	ProjectID      int64  `json:"project_id"`
	Kind           string `json:"kind" enum:"path,url"`
	Pattern        string `json:"pattern"`
	AssigneeUserID int64  `json:"assignee_user_id"`
	Position       int    `json:"position"`
}

func ruleOut(r workflow.OwnershipRule) OwnershipRule { return OwnershipRule(r) }

type projectRefIn struct {
	Project string `path:"project" doc:"Project id or slug"`
}

type projectsOut struct {
	Body struct {
		Projects []Project `json:"projects"`
	}
}

type projectOutBody struct{ Body Project }

type createProjectIn struct {
	Body struct {
		Slug     string `json:"slug" minLength:"1" maxLength:"50" pattern:"^[a-z0-9]([a-z0-9-]*[a-z0-9])?$"`
		Name     string `json:"name" minLength:"1" maxLength:"100"`
		Platform string `json:"platform,omitempty" maxLength:"64" doc:"SDK platform, e.g. python, javascript; default other"`
	}
}

// CreatedProject is a new project with its default key.
type CreatedProject struct {
	Project Project `json:"project"`
	Key     Key     `json:"key"`
}

type createProjectOut struct{ Body CreatedProject }

type updateProjectIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Body    struct {
		Name           *string         `json:"name,omitempty" maxLength:"100"`
		Platform       *string         `json:"platform,omitempty" maxLength:"64"`
		AllowedOrigins []string        `json:"allowed_origins,omitempty" doc:"Replaces the list; [] means [\"*\"]."`
		InboundFilters json.RawMessage `json:"inbound_filters,omitempty" doc:"Replaces the inbound filter settings (JSON object)."`
		DailyCap       *int64          `json:"daily_cap,omitempty" minimum:"0" doc:"Events accepted per day."`
		ClearDailyCap  bool            `json:"clear_daily_cap,omitempty" doc:"Remove the daily cap."`
		Disabled       *bool           `json:"disabled,omitempty" doc:"A disabled project stops accepting events."`
	}
}

type keysOut struct {
	Body struct {
		Keys []Key `json:"keys"`
	}
}

type keyOutBody struct{ Body Key }

type createKeyIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Body    struct {
		Label string `json:"label,omitempty" maxLength:"100"`
	}
}

type keyRefIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	KeyID   int64  `path:"key_id"`
}

type rulesOut struct {
	Body struct {
		Rules []OwnershipRule `json:"rules"`
	}
}

type ruleOutBody struct{ Body OwnershipRule }

type addRuleIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	Body    struct {
		Kind           string `json:"kind" enum:"path,url"`
		Pattern        string `json:"pattern" minLength:"1" maxLength:"500" doc:"* matches any run of characters, ? one character"`
		AssigneeUserID int64  `json:"assignee_user_id"`
	}
}

type ruleRefIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	RuleID  int64  `path:"rule_id"`
}

type updateRuleIn struct {
	Project string `path:"project" doc:"Project id or slug"`
	RuleID  int64  `path:"rule_id"`
	Body    struct {
		Pattern        *string `json:"pattern,omitempty" maxLength:"500"`
		AssigneeUserID *int64  `json:"assignee_user_id,omitempty"`
		Position       *int    `json:"position,omitempty"`
	}
}

func (a *API) registerProjects() {
	t := tagProjects
	pr, pw := tokens.ScopeProjectsRead, tokens.ScopeProjectsWrite
	reg(a, op{id: "list-projects", method: http.MethodGet, path: "/projects", tag: t, acc: read(pr),
		summary: "List projects with unresolved issue counts"}, a.listProjects)
	reg(a, op{id: "get-project", method: http.MethodGet, path: "/projects/{project}", tag: t, acc: read(pr),
		summary: "Get a project by id or slug", errs: []int{http.StatusNotFound}}, a.getProject)
	reg(a, op{id: "create-project", method: http.MethodPost, path: "/projects", tag: t, acc: adminWrite(pw, "project.create"),
		status: http.StatusCreated, summary: "Create a project and its first DSN key",
		desc: "Default inbound filters (browser extensions, web crawlers) are applied.",
		errs: []int{http.StatusBadRequest, http.StatusConflict}}, a.createProject)
	reg(a, op{id: "update-project", method: http.MethodPatch, path: "/projects/{project}", tag: t, acc: adminWrite(pw, "project.update"),
		summary: "Change a project's name, platform, allowed origins, inbound filters, daily cap or disabled state",
		errs:    []int{http.StatusBadRequest, http.StatusNotFound}}, a.updateProject)
	reg(a, op{id: "list-keys", method: http.MethodGet, path: "/projects/{project}/keys", tag: t, acc: read(pr),
		summary: "List a project's DSN keys", errs: []int{http.StatusNotFound}}, a.listKeys)
	reg(a, op{id: "create-key", method: http.MethodPost, path: "/projects/{project}/keys", tag: t, acc: adminWrite(pw, "key.create"),
		status: http.StatusCreated, summary: "Add a DSN key", errs: []int{http.StatusNotFound}}, a.createKey)
	reg(a, op{id: "revoke-key", method: http.MethodDelete, path: "/projects/{project}/keys/{key_id}", tag: t,
		acc: adminWrite(pw, "key.disable"), status: http.StatusNoContent,
		summary: "Revoke (disable) a DSN key", desc: "Keys are never deleted; SDKs using it are refused.",
		errs: []int{http.StatusNotFound}}, a.revokeKey)
	reg(a, op{id: "rotate-key", method: http.MethodPost, path: "/projects/{project}/keys/{key_id}/rotate", tag: t,
		acc: adminWrite(pw, "key.rotate"), status: http.StatusCreated,
		summary: "Replace a DSN key with a new one (the old one is disabled)", errs: []int{http.StatusNotFound}}, a.rotateKey)
	reg(a, op{id: "list-ownership-rules", method: http.MethodGet, path: "/projects/{project}/ownership-rules", tag: t, acc: read(pr),
		summary: "List a project's ownership rules in evaluation order"}, a.listRules)
	reg(a, op{id: "add-ownership-rule", method: http.MethodPost, path: "/projects/{project}/ownership-rules", tag: t,
		acc: adminWrite(pw, "ownership.create"), status: http.StatusCreated, summary: "Add an ownership rule at the end",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.addRule)
	reg(a, op{id: "update-ownership-rule", method: http.MethodPatch, path: "/projects/{project}/ownership-rules/{rule_id}", tag: t,
		acc: adminWrite(pw, "ownership.update"), summary: "Change an ownership rule",
		errs: []int{http.StatusBadRequest, http.StatusNotFound}}, a.updateRule)
	reg(a, op{id: "delete-ownership-rule", method: http.MethodDelete, path: "/projects/{project}/ownership-rules/{rule_id}", tag: t,
		acc: adminWrite(pw, "ownership.delete"), status: http.StatusNoContent, summary: "Remove an ownership rule",
		errs: []int{http.StatusNotFound}}, a.deleteRule)
}

// project resolves a path reference: a numeric id, else a slug.
func (a *API) project(ctx context.Context, ref string) (projects.Project, error) {
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil && id > 0 {
		p, err := a.d.Projects.GetProject(ctx, id)
		if err == nil {
			return p, nil
		}
	}
	p, err := a.d.Projects.GetProjectBySlug(ctx, ref)
	if err != nil {
		return projects.Project{}, a.fail(ctx, err)
	}
	return p, nil
}

func (a *API) withStats(ctx context.Context, ps ...projects.Project) ([]Project, error) {
	stats, err := a.d.Issues.ProjectStats(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := make([]Project, 0, len(ps))
	for _, p := range ps {
		po := projectOut(p)
		if s, ok := stats[p.ID]; ok {
			po.Unresolved, po.LastSeen = s.Unresolved, tptr(s.LastSeen)
		}
		out = append(out, po)
	}
	return out, nil
}

func (a *API) listProjects(ctx context.Context, _ *struct{}) (*projectsOut, error) {
	ps, err := a.d.Projects.ListProjects(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &projectsOut{}
	if out.Body.Projects, err = a.withStats(ctx, ps...); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *API) getProject(ctx context.Context, in *projectRefIn) (*projectOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	list, err := a.withStats(ctx, p)
	if err != nil {
		return nil, err
	}
	return &projectOutBody{Body: list[0]}, nil
}

func (a *API) createProject(ctx context.Context, in *createProjectIn) (*createProjectOut, error) {
	b := in.Body
	p, k, err := a.d.Projects.CreateProjectWithFilters(ctx, callerFrom(ctx).actor(), b.Slug, b.Name, b.Platform, a.d.DefaultInboundFilters)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	ko, err := a.keyOut(k)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &createProjectOut{Body: CreatedProject{Project: projectOut(p), Key: ko}}, nil
}

func (a *API) updateProject(ctx context.Context, in *updateProjectIn) (*projectOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	actor, b := callerFrom(ctx).actor(), in.Body
	if b.Name != nil || b.Platform != nil || b.DailyCap != nil || b.ClearDailyCap {
		if _, err := a.d.Projects.UpdateProject(ctx, actor, p.ID, projects.ProjectUpdate{Name: b.Name, Platform: b.Platform,
			DailyCap: b.DailyCap, ClearDailyCap: b.ClearDailyCap}); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	if b.AllowedOrigins != nil {
		if err := a.d.Projects.SetAllowedOrigins(ctx, actor, p.ID, b.AllowedOrigins); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	if len(b.InboundFilters) > 0 {
		if err := a.d.Projects.SetInboundFilters(ctx, actor, p.ID, b.InboundFilters); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	if b.Disabled != nil && *b.Disabled != (p.DisabledAt != nil) {
		if err := a.d.Projects.SetDisabled(ctx, actor, p.ID, *b.Disabled); err != nil {
			return nil, a.fail(ctx, err)
		}
	}
	return a.getProject(ctx, &projectRefIn{Project: strconv.FormatInt(p.ID, 10)})
}

func (a *API) listKeys(ctx context.Context, in *projectRefIn) (*keysOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	ks, err := a.d.Projects.ListKeys(ctx, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &keysOut{}
	out.Body.Keys = make([]Key, 0, len(ks))
	for _, k := range ks {
		ko, err := a.keyOut(k)
		if err != nil {
			return nil, a.fail(ctx, err)
		}
		out.Body.Keys = append(out.Body.Keys, ko)
	}
	return out, nil
}

func (a *API) createKey(ctx context.Context, in *createKeyIn) (*keyOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	k, err := a.d.Projects.CreateKey(ctx, callerFrom(ctx).actor(), p.ID, in.Body.Label)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	ko, err := a.keyOut(k)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &keyOutBody{Body: ko}, nil
}

// projectKey checks the key belongs to the project in the path.
func (a *API) projectKey(ctx context.Context, in *keyRefIn) (projects.Key, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return projects.Key{}, err
	}
	k, err := a.d.Projects.GetKey(ctx, in.KeyID)
	if err != nil || k.ProjectID != p.ID {
		return projects.Key{}, problem(http.StatusNotFound, "not_found", "no such key in this project")
	}
	return k, nil
}

func (a *API) revokeKey(ctx context.Context, in *keyRefIn) (*noContent, error) {
	k, err := a.projectKey(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := a.d.Projects.DisableKey(ctx, callerFrom(ctx).actor(), k.ID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) rotateKey(ctx context.Context, in *keyRefIn) (*keyOutBody, error) {
	k, err := a.projectKey(ctx, in)
	if err != nil {
		return nil, err
	}
	nk, err := a.d.Projects.RotateKey(ctx, callerFrom(ctx).actor(), k.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	ko, err := a.keyOut(nk)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &keyOutBody{Body: ko}, nil
}

func (a *API) listRules(ctx context.Context, in *projectRefIn) (*rulesOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	rs, err := a.d.Workflow.ListOwnershipRules(ctx, p.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &rulesOut{}
	out.Body.Rules = make([]OwnershipRule, 0, len(rs))
	for _, r := range rs {
		out.Body.Rules = append(out.Body.Rules, ruleOut(r))
	}
	return out, nil
}

func (a *API) addRule(ctx context.Context, in *addRuleIn) (*ruleOutBody, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	r, err := a.d.Workflow.AddOwnershipRule(ctx, callerFrom(ctx).actor(), p.ID, in.Body.Kind, in.Body.Pattern, in.Body.AssigneeUserID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &ruleOutBody{Body: ruleOut(r)}, nil
}

// projectRule checks the rule belongs to the project in the path.
func (a *API) projectRule(ctx context.Context, project string, ruleID int64) (projects.Project, error) {
	p, err := a.project(ctx, project)
	if err != nil {
		return p, err
	}
	rs, err := a.d.Workflow.ListOwnershipRules(ctx, p.ID)
	if err != nil {
		return p, a.fail(ctx, err)
	}
	for _, r := range rs {
		if r.ID == ruleID {
			return p, nil
		}
	}
	return p, problem(http.StatusNotFound, "not_found", "no such rule in this project")
}

func (a *API) updateRule(ctx context.Context, in *updateRuleIn) (*ruleOutBody, error) {
	if _, err := a.projectRule(ctx, in.Project, in.RuleID); err != nil {
		return nil, err
	}
	r, err := a.d.Workflow.UpdateOwnershipRule(ctx, callerFrom(ctx).actor(), in.RuleID, workflow.RuleUpdate{
		Pattern: in.Body.Pattern, AssigneeUserID: in.Body.AssigneeUserID, Position: in.Body.Position})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &ruleOutBody{Body: ruleOut(r)}, nil
}

func (a *API) deleteRule(ctx context.Context, in *ruleRefIn) (*noContent, error) {
	if _, err := a.projectRule(ctx, in.Project, in.RuleID); err != nil {
		return nil, err
	}
	if err := a.d.Workflow.DeleteOwnershipRule(ctx, callerFrom(ctx).actor(), in.RuleID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}
