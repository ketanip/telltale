// Package api is the management API (task 5.4): huma v2 on the server's http.ServeMux, OpenAPI 3.1 at
// <prefix>/openapi.json, every operation under <prefix>/api/v1/ (never the ingest path
// /api/{project_id}/envelope/). The UI (through the Hey API SDK, D22), Restish and later the MCP server all
// use these operations, so one permission check covers all of them.
//
// Handlers are thin: they resolve the caller, call a module service and map its errors (errors.go). Every
// state change goes through a service that writes its activity entry in the same transaction, with the
// actor taken from the credential, never from the body (D18).
//
// # Credentials
//
//   - Session cookie (the UI, via ui): identity's IPAllowlist → CSRF → SessionMiddleware, then each
//     operation requires a session (RequireSession semantics: restricted sessions only reach whoami,
//     sign-out, change-password and TOTP setup).
//   - Bearer API or agent token (via api, or cli with the header X-Telltale-Via: cli): Authenticate →
//     Allow (per-token rate limit, 429 + Retry-After) → the operation's scope (403) → for writes the D16
//     decision (Deny 403, Propose 202 through Proposer, Allow) and the agent's daily budget (429).
//
// Operations a token can never use (sign-in, 2FA, token creation, members and org changes that need a
// re-authentication) accept only the session cookie. See access in auth.go and docs/guides/api.md.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/ketanip/telltale/internal/modules/alerts"
	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/agentwork"
	"github.com/ketanip/telltale/internal/modules/errortracker/retention"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/monitors"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/modules/ops/activityview"
	"github.com/ketanip/telltale/internal/modules/projects"
	"github.com/ketanip/telltale/internal/modules/releases"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
)

// BasePath is where every operation lives, below the url's path prefix.
const BasePath = "/api/v1"

// ViaHeader lets a token client say it is the CLI: "X-Telltale-Via: cli" records via cli instead of api
// (Restish sends it from its profile, docs/guides/api.md). Any other value is ignored.
const ViaHeader = "X-Telltale-Via"

// Deps are the services the API calls. All are required except Proposer, Budget and Logger.
type Deps struct {
	Config   *config.Config
	Version  string
	Identity *identity.Service
	Tokens   *tokens.Service
	Workflow *workflow.Service
	Search   search.Searcher
	Issues   errortracker.IssueReader
	Eraser   *retention.Eraser
	Activity *activityview.Service
	Projects *projects.Repository
	// Notifications, Alerts, Monitors and Releases back the channel, alert rule, monitor and release operations;
	// an area whose service is nil is not mounted.
	Notifications *notifications.Service
	Alerts        *alerts.Service
	Monitors      *monitors.Service
	Releases      *releases.Service
	// AgentWork backs claims, notes, linked fixes and issue exports; AgentTriggers the agent triggers (Phase 11).
	// nil leaves those operations out.
	AgentWork     *agentwork.Service
	AgentTriggers *agentwork.Triggers

	// TrustedProxies are server.trusted_proxies, parsed (identity.ClientIP).
	TrustedProxies []netip.Prefix
	// DefaultInboundFilters are stored on every project created through the API (filters.DefaultConfig).
	DefaultInboundFilters json.RawMessage
	// DSN builds a key's DSN from the public base URL (app.DSN).
	DSN func(publicKey string, projectID int64) (string, error)
	// Budget checks an agent token's daily action budget before a write (tokens.CheckBudget); nil skips it.
	Budget func(ctx context.Context, p tokens.Principal) error
	// Proposer turns approval-mode agent writes into proposals (task 5.6). nil answers 403
	// approval_not_available. Left nil with Proposals set, the API uses Proposals (proposals.go).
	Proposer Proposer
	// Proposals stores approval-mode agent changes and backs the proposal operations (task 5.6); nil leaves
	// those operations out.
	Proposals *proposals.Service
	// BudgetUsed counts an agent's state-changing actions today (tokens.BudgetUsed) for the agent context;
	// nil leaves the budget counts out.
	BudgetUsed func(ctx context.Context, p tokens.Principal) (int, error)

	Clock  clock.Clock
	Logger *slog.Logger
}

// API is the built management API. Mount registers it on a mux.
type API struct {
	d       Deps
	prefix  string
	cookie  identity.CookieConfig
	h       huma.API
	clk     clock.Clock
	log     *slog.Logger
	allowIP []netip.Prefix

	agentState // operation index, MCP tools and llms.txt (mcp_dispatch.go)
}

// New checks the dependencies and derives the cookie and path prefix from telltale.yml url (D19).
func New(d Deps) (*API, error) {
	if d.Config == nil || d.Identity == nil || d.Tokens == nil || d.Workflow == nil || d.Search == nil ||
		d.Issues == nil || d.Eraser == nil || d.Activity == nil || d.Projects == nil || d.DSN == nil {
		return nil, errors.New("api: missing dependency")
	}
	cookie, err := identity.NewCookieConfig(d.Config.BaseURL())
	if err != nil {
		return nil, err
	}
	prefix, err := pathPrefix(d.Config.BaseURL())
	if err != nil {
		return nil, err
	}
	a := &API{d: d, prefix: prefix, cookie: cookie, clk: d.Clock, log: d.Logger, allowIP: d.Config.Auth.ParsedIPAllowlist()}
	if a.clk == nil {
		a.clk = clock.System{}
	}
	if a.log == nil {
		a.log = slog.Default()
	}
	if a.d.Proposer == nil && a.d.Proposals != nil {
		a.d.Proposer = storeProposer{a}
	}
	return a, nil
}

// humaConfig returns the huma configuration: OpenAPI 3.1, both security schemes, the server URL from
// config.BaseURL(), no built-in docs page (it loads scripts from a CDN) and no $schema links in bodies.
func (a *API) humaConfig() huma.Config {
	c := huma.DefaultConfig("Telltale", a.d.Version)
	c.CreateHooks = nil // no $schema fields or Link headers: keeps the generated SDK types clean
	c.DocsPath = ""
	c.SchemasPath = ""
	c.Info.Description = "Management API of Telltale, a self-hosted Sentry®-compatible error tracker. " +
		"Authenticate with the session cookie (UI) or `Authorization: Bearer tt_api_…` / `tt_agent_…`. " +
		"Errors are RFC 9457 problem JSON with a machine-readable `code`."
	c.Servers = []*huma.Server{{URL: a.d.Config.BaseURL(), Description: "This Telltale server (telltale.yml url)"}}
	c.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		schemeBearer: {Type: "http", Scheme: "bearer", BearerFormat: "tt_api_… or tt_agent_…",
			Description: "API token (acts as the person who created it) or agent token (acts as the agent)."},
		schemeCookie: {Type: "apiKey", In: "cookie", Name: a.cookie.Name,
			Description: "Session cookie set by sign-in (UI). Unsafe methods must send an Origin matching the server url."},
	}
	c.Tags = []*huma.Tag{
		{Name: tagAuth, Description: "Sign-in, sessions, password and two-factor (session cookie only)."},
		{Name: tagOrg, Description: "Organisation settings."},
		{Name: tagBranding, Description: "Logo, favicon, app name and brand colours."},
		{Name: tagMembers, Description: "People who sign in."},
		{Name: tagProjects, Description: "Projects, DSN keys and ownership rules."},
		{Name: tagIssues, Description: "Issue search and workflow."},
		{Name: tagEvents, Description: "Events of an issue."},
		{Name: tagComments, Description: "Comments and watchers of an issue."},
		{Name: tagTokens, Description: "API and agent tokens."},
		{Name: tagActivity, Description: "The activity log: who did what (people, agents, system)."},
		{Name: tagCompliance, Description: "Data mode (compliance presets) and end-user data requests."},
		{Name: tagNotifications, Description: "Notification channels, the delivery log and my notification preferences."},
		{Name: tagAlerts, Description: "Alert rules and issue alert mutes."},
		{Name: tagMonitors, Description: "Cron, heartbeat and uptime monitors."},
		{Name: tagReleases, Description: "Releases, deploys, environments and release health."},
	}
	return c
}

const (
	schemeBearer = "bearer"
	schemeCookie = "cookie"

	tagAuth       = "auth"
	tagOrg        = "org"
	tagBranding   = "branding"
	tagMembers    = "members"
	tagProjects   = "projects"
	tagIssues     = "issues"
	tagEvents     = "events"
	tagComments   = "comments"
	tagTokens     = "tokens"
	tagActivity   = "activity"
	tagCompliance = "compliance"

	tagNotifications = "notifications"
	tagAlerts        = "alerts"
	tagMonitors      = "monitors"
	tagReleases      = "releases"
)

// Mount registers every operation and the OpenAPI documents on mux, below the url's path prefix. Each
// route is wrapped in the credential chain (IPAllowlist → CSRF → SessionMiddleware → bearer token). It
// returns the huma API (the MCP server of task 5.5 reads its operations).
func (a *API) Mount(mux *http.ServeMux) huma.API {
	a.h = humago.NewWithPrefix(wrapMux{mux: mux, wrap: a.chain}, a.prefix, a.humaConfig())
	a.registerAuth()
	a.registerOrg()
	a.registerBranding()
	a.registerMembers()
	a.registerProjects()
	a.registerIssues()
	a.registerEvents()
	a.registerComments()
	a.registerTokens()
	a.registerActivity()
	a.registerCompliance()
	// Optional areas: absent services leave their operations out (the app always wires all four).
	if a.d.Notifications != nil {
		a.registerNotifications()
	}
	if a.d.Alerts != nil {
		a.registerAlerts()
	}
	if a.d.Monitors != nil {
		a.registerMonitors()
	}
	if a.d.Releases != nil {
		a.registerReleases()
	}
	if a.d.Proposals != nil {
		a.registerProposals()
	}
	a.registerAgentContext()
	if a.d.AgentWork != nil {
		a.registerAgentWork()
	}
	// Remote MCP at <prefix>/mcp and <prefix>/llms.txt (task 5.5): built from the operations above.
	a.mountAgents(mux)
	return a.h
}

// wrapMux is the humago Mux: every route huma registers goes through wrap.
type wrapMux struct {
	mux  *http.ServeMux
	wrap func(http.Handler) http.Handler
}

func (m wrapMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.mux.Handle(pattern, m.wrap(http.HandlerFunc(h)))
}

func (m wrapMux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.mux.ServeHTTP(w, r) }

// op describes one operation for reg.
type op struct {
	id      string // stable operationId, kebab-case verb-noun (Restish command name)
	method  string
	path    string // below BasePath
	tag     string
	summary string
	desc    string
	status  int // default status; 0 = 200 (201 for POST creating something is set explicitly)
	acc     access
	errs    []int
	maxBody int64
	// resp overrides documented responses (e.g. a binary image instead of huma's base64 JSON for []byte).
	resp map[string]*huma.Response
	// mcp exposes the operation as an MCP tool even when the default selection (mcp_tools.go) leaves it out.
	mcp bool
}

// reg registers one operation with its access guard, security requirement, x-cli and x-telltale
// extensions and documented error responses.
func reg[I, O any](a *API, o op, h func(context.Context, *I) (*O, error)) {
	hop := huma.Operation{
		OperationID: o.id,
		Method:      o.method,
		Path:        BasePath + o.path,
		Summary:     o.summary,
		Description: o.desc,
		Tags:        []string{o.tag},
		Middlewares: huma.Middlewares{a.guard(o.acc)},
		Extensions: map[string]any{
			"x-cli-name":      o.id,
			"x-telltale-auth": o.acc.describe(),
		},
		Errors:       append(o.acc.errors(), o.errs...),
		MaxBodyBytes: o.maxBody,
	}
	if o.status != 0 {
		hop.DefaultStatus = o.status
	}
	if o.mcp {
		hop.Extensions["x-telltale-mcp"] = true
	}
	hop.Security = o.acc.security()
	if o.acc.action != "" && o.acc.scope != "" {
		hop.Extensions["x-telltale-action"] = o.acc.action
		hop.Responses = map[string]*huma.Response{
			"202": {Description: "Approval required: an approval-mode agent's change became a proposal a person must approve.",
				Content: map[string]*huma.MediaType{"application/json": {Schema: a.h.OpenAPI().Components.Schemas.Schema(
					approvalType, true, "ApprovalRequired")}}},
		}
	}
	if o.resp != nil {
		if hop.Responses == nil {
			hop.Responses = map[string]*huma.Response{}
		}
		for k, v := range o.resp {
			hop.Responses[k] = v
		}
	}
	huma.Register(a.h, hop, h)
}

func pathPrefix(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", errors.New("api: url must be an absolute URL")
	}
	return strings.TrimRight(u.Path, "/"), nil
}

// tptr returns t in UTC, or nil when t is nil or zero.
func tptr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}
