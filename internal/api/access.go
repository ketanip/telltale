package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// ---- credentials on the request context -----------------------------------------------------------------

type callerKey struct{}

// caller is who sent the request: a session (UI) or a token. Exactly one of sess and tok is set on an
// authenticated request; neither on an anonymous one.
type caller struct {
	sess *identity.Session
	tok  *tokens.Principal
	via  string // ui for sessions; api, cli (X-Telltale-Via) for tokens; mcp for tool calls
	w    http.ResponseWriter
	r    *http.Request
	// approval is set when an approved proposal is replayed as the agent (task 5.6, proposals.go).
	approval *replayApproval
}

func callerFrom(ctx context.Context) *caller {
	c, _ := ctx.Value(callerKey{}).(*caller)
	if c == nil {
		return &caller{}
	}
	return c
}

// actor is the activity actor of the request (D18): the session's user (via ui), the agent of an agent
// token, or the creator of an API token (via api/cli).
func (c *caller) actor() activity.Actor {
	switch {
	case c.tok != nil:
		return c.tok.Actor(c.via)
	case c.sess != nil:
		return c.sess.Principal(activity.ViaUI).Actor()
	}
	return activity.SystemActor("anonymous") // never used for a write: guard refuses anonymous callers
}

// principal is the identity principal of a session. Identity operations that change people or settings are
// session-only; a token maps to its creator without admin rights or re-authentication.
func (c *caller) principal() identity.Principal {
	if c.sess != nil {
		return c.sess.Principal(activity.ViaUI)
	}
	if c.tok != nil {
		return identity.Principal{UserID: c.tok.CreatedByUserID, Username: c.tok.CreatedByName, Role: identity.RoleMember, Via: c.via}
	}
	return identity.Principal{}
}

// userID is the person behind the request (assigned:me): the session's user or an API token's creator; 0
// for agents.
func (c *caller) userID() int64 {
	switch {
	case c.sess != nil:
		return c.sess.User.ID
	case c.tok != nil && !c.tok.IsAgent():
		return c.tok.CreatedByUserID
	}
	return 0
}

func (c *caller) isAdmin() bool { return c.sess != nil && c.sess.User.Role == identity.RoleAdmin }

func (a *API) clientIP(r *http.Request) netip.Addr { return identity.ClientIP(r, a.d.TrustedProxies) }

// chain wraps every API route: IPAllowlist → CSRF → SessionMiddleware → bearer token → caller on the
// context. Sessions and tokens are both resolved here; each operation's guard then says which it accepts.
func (a *API) chain(h http.Handler) http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		c := &caller{w: w, r: r}
		if authz := r.Header.Get("Authorization"); authz != "" {
			scheme, tok, _ := strings.Cut(authz, " ")
			if !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
				writeProblem(w, problem(http.StatusUnauthorized, "invalid_token", "use Authorization: Bearer <token>"))
				return
			}
			p, err := a.d.Tokens.Authenticate(r.Context(), strings.TrimSpace(tok))
			if err != nil {
				if !errors.Is(err, tokens.ErrInvalidToken) {
					a.log.Error("api: token check failed", "err", err)
					writeProblem(w, problem(http.StatusServiceUnavailable, "unavailable", "try again shortly"))
					return
				}
				writeProblem(w, problem(http.StatusUnauthorized, "invalid_token", "invalid, expired or revoked token"))
				return
			}
			if ok, wait := a.d.Tokens.Allow(p); !ok {
				writeProblem(w, problem(http.StatusTooManyRequests, "rate_limited", "token rate limit reached").retryAfter(wait))
				return
			}
			c.tok, c.via = &p, activity.ViaAPI
			if strings.EqualFold(r.Header.Get(ViaHeader), activity.ViaCLI) {
				c.via = activity.ViaCLI
			}
		} else if sess := identity.SessionFrom(r.Context()); sess != nil {
			c.sess, c.via = sess, activity.ViaUI
		}
		r = r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
		c.r = r
		h.ServeHTTP(w, r)
	})
	// Same order and rules as identity.IPAllowlist → identity.CSRF → SessionMiddleware, with the two refusals
	// written as problem JSON like every other API error.
	session := a.d.Identity.SessionMiddleware(a.cookie)(inner)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An in-process call (MCP tool call, proposal replay; mcp_dispatch.go) already carries its
		// authenticated caller. Only code in this package can put it on the context, never a client.
		if ic, ok := r.Context().Value(internalKey{}).(*caller); ok && ic != nil {
			c := *ic
			c.w = w
			r = r.WithContext(context.WithValue(r.Context(), callerKey{}, &c))
			c.r = r
			w.Header().Set("Cache-Control", "no-store")
			h.ServeHTTP(w, r)
			return
		}
		if len(a.allowIP) > 0 {
			ip := a.clientIP(r)
			if !ip.IsValid() || !slices.ContainsFunc(a.allowIP, func(p netip.Prefix) bool { return p.Contains(ip) }) {
				writeProblem(w, problem(http.StatusForbidden, "ip_not_allowed", "this address may not use Telltale"))
				return
			}
		}
		// CSRF (D24): unsafe requests carrying the session cookie must come from this server's origin. A
		// cookie-less request a browser sent cross-site (it carries Origin) is refused too, so another site
		// cannot sign a visitor in to an account of its choosing (login CSRF, S3). Clients without a cookie
		// and without Origin (curl, SDK generators) and bearer-token requests are not exposed and pass.
		if a.cookie.Token(r) != "" || (r.Header.Get("Authorization") == "" && r.Header.Get("Origin") != "") {
			if err := identity.CheckOrigin(r, a.d.Config.BaseURL()); err != nil {
				writeProblem(w, problem(http.StatusForbidden, "bad_origin", message(err)))
				return
			}
		}
		// The server has no ReadTimeout (ingest sets its own); bound how long a management request may take
		// to send its body, so slow bodies cannot hold connections open (S6).
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(apiReadTimeout))
		session.ServeHTTP(w, r)
	})
}

// apiReadTimeout bounds reading a management API request (headers are bounded by the server's
// ReadHeaderTimeout). The largest bodies are branding images (512 KB) and proposals (1 MiB).
const apiReadTimeout = 60 * time.Second

// ---- per-operation access -------------------------------------------------------------------------------

// access says who may call an operation.
type access struct {
	public          bool         // no credential needed
	sessionOnly     bool         // the session cookie only (tokens get 403 session_required)
	allowRestricted bool         // a restricted session (password change, 2FA setup) may call it
	admin           bool         // the session's user must be an admin (services check this too where they can)
	anyToken        bool         // any token may call it, without a scope (whoami)
	scope           tokens.Scope // the scope a token needs; "" with !anyToken = tokens refused
	action          string       // a state change (dotted activity action): D16 decision + budget for tokens
}

func pub() access                { return access{public: true} }
func sessionOnly() access        { return access{sessionOnly: true} }
func sessionRestricted() access  { return access{sessionOnly: true, allowRestricted: true} }
func adminSession() access       { return access{sessionOnly: true, admin: true} }
func read(s tokens.Scope) access { return access{scope: s} }
func adminRead(s tokens.Scope) access {
	return access{scope: s, admin: true}
}
func write(s tokens.Scope, action string) access { return access{scope: s, action: action} }
func adminWrite(s tokens.Scope, action string) access {
	return access{scope: s, action: action, admin: true}
}

func (ac access) tokensAllowed() bool {
	return !ac.public && !ac.sessionOnly && (ac.anyToken || ac.scope != "")
}

func (ac access) security() []map[string][]string {
	switch {
	case ac.public:
		return nil
	case ac.tokensAllowed():
		return []map[string][]string{{schemeBearer: {}}, {schemeCookie: {}}}
	default:
		return []map[string][]string{{schemeCookie: {}}}
	}
}

func (ac access) errors() []int {
	if ac.public {
		return nil
	}
	e := []int{http.StatusUnauthorized, http.StatusForbidden}
	if ac.tokensAllowed() {
		e = append(e, http.StatusTooManyRequests)
	}
	return e
}

// describe is the x-telltale-auth extension: machine-readable access rules (MCP, docs).
func (ac access) describe() map[string]any {
	m := map[string]any{}
	switch {
	case ac.public:
		m["credential"] = "none"
	case ac.tokensAllowed():
		m["credential"] = "session_or_token"
	default:
		m["credential"] = "session"
	}
	if ac.scope != "" {
		m["scope"] = string(ac.scope)
	}
	if ac.admin {
		m["admin_session"] = true
	}
	if ac.action != "" {
		m["action"] = ac.action
	}
	return m
}

// guard enforces access for one operation (after chain resolved the credential).
func (a *API) guard(ac access) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if ac.public {
			next(ctx)
			return
		}
		c := callerFrom(ctx.Context())
		switch {
		case c.tok != nil:
			if !ac.tokensAllowed() {
				writeProblemCtx(ctx, problem(http.StatusForbidden, "session_required", "this needs a signed-in person (session cookie), not a token"))
				return
			}
			if ac.scope != "" && !c.tok.Has(ac.scope) {
				writeProblemCtx(ctx, problem(http.StatusForbidden, "missing_scope", "the token lacks the scope "+string(ac.scope)))
				return
			}
			// Admin-only operations: a token never does what its creator could not do in the UI (S1). A
			// member's token with projects:write cannot create keys; a demoted admin's tokens lose these.
			if ac.admin && !c.tok.CreatorAdmin {
				writeProblemCtx(ctx, problem(http.StatusForbidden, "admin_required", "only tokens created by an admin can do this"))
				return
			}
			if c.approval != nil && !a.replayAllowed(ctx, c, ac) {
				return
			}
			if ac.action != "" && !a.decide(ctx, c, ac) {
				return
			}
		case c.sess != nil:
			if !ac.allowRestricted {
				if err := c.sess.RestrictionError(); err != nil {
					writeProblemCtx(ctx, problem(http.StatusForbidden, c.sess.Restriction(), message(err)))
					return
				}
			}
			if ac.admin && !c.isAdmin() {
				writeProblemCtx(ctx, problem(http.StatusForbidden, "admin_required", "only admins can do this"))
				return
			}
		default:
			writeProblemCtx(ctx, problem(http.StatusUnauthorized, "unauthenticated", "sign in or send a token"))
			return
		}
		next(ctx)
	}
}

// decide applies D16 to a token write: Deny → 403, Propose → 202 through the Proposer (403
// approval_not_available without one), Allow → the agent's daily budget (429 when used up). It reports
// whether the handler may run.
func (a *API) decide(ctx huma.Context, c *caller, ac access) bool {
	p := *c.tok
	switch p.Decide(ac.action) {
	case tokens.Deny:
		if tokens.IsDiscardOrDelete(ac.action) {
			writeProblemCtx(ctx, problem(http.StatusForbidden, "agent_forbidden", "agents may never discard or delete (D16)"))
		} else {
			writeProblemCtx(ctx, problem(http.StatusForbidden, "read_only", "this agent token is read-only"))
		}
		return false
	case tokens.Propose:
		if c.approval != nil {
			break // replaying an approved proposal: a person said yes; the budget still applies below
		}
		if a.d.Proposer == nil {
			writeProblemCtx(ctx, problem(http.StatusForbidden, "approval_not_available",
				"this agent needs a person's approval for changes, and approvals are not available yet"))
			return false
		}
		prop, err := a.proposal(ctx, c, ac.action)
		if err != nil {
			writeProblemCtx(ctx, problem(http.StatusBadRequest, "invalid_input", "cannot read the request body"))
			return false
		}
		rec, err := a.d.Proposer.Propose(ctx.Context(), prop)
		if err != nil {
			e := a.fail(ctx.Context(), err)
			var pr *Problem
			if errors.As(e, &pr) {
				writeProblemCtx(ctx, pr)
			}
			return false
		}
		ctx.SetHeader("Content-Type", "application/json")
		ctx.SetStatus(http.StatusAccepted)
		_ = json.NewEncoder(ctx.BodyWriter()).Encode(ApprovalRequired{Status: "approval_required", ProposalID: rec.ID,
			Message: "a person must approve this change before it happens"})
		return false
	}
	if a.d.Budget != nil {
		if err := a.d.Budget(ctx.Context(), p); err != nil {
			if errors.Is(err, tokens.ErrBudgetExhausted) {
				_, end := a.d.Tokens.DayBounds(a.clk.Now())
				writeProblemCtx(ctx, problem(http.StatusTooManyRequests, "budget_exhausted",
					"this agent has used its daily action budget").retryAfter(end.Sub(a.clk.Now())))
				return false
			}
			e := a.fail(ctx.Context(), err)
			var pr *Problem
			if errors.As(e, &pr) {
				writeProblemCtx(ctx, pr)
			}
			return false
		}
	}
	return true
}

// ---- approval proposals (task 5.6) ----------------------------------------------------------------------

// Proposer records an approval-mode agent's state change as a proposal a person approves or rejects
// (D16, task 5.6). The operation did not run; approving it later replays OperationID with PathParams and
// Body, recording both actors (proposed by the agent, approved by the person).
type Proposer interface {
	Propose(ctx context.Context, p Proposal) (ProposalReceipt, error)
}

// Proposal is one proposed change.
type Proposal struct {
	OperationID string
	Action      string // dotted activity action, e.g. issue.resolve
	Method      string
	Path        string // request path as sent
	PathParams  map[string]string
	Body        json.RawMessage // request body as sent (may be empty)
	Actor       activity.Actor  // the agent (via, trust level)
	Token       tokens.Principal
}

// ProposalReceipt identifies a stored proposal.
type ProposalReceipt struct {
	ID int64
}

// ApprovalRequired is the 202 body for an approval-mode agent's change.
type ApprovalRequired struct {
	Status     string `json:"status" enum:"approval_required"`
	ProposalID int64  `json:"proposal_id,omitempty" doc:"The proposal a person must approve."`
	Message    string `json:"message"`
}

var approvalType = reflect.TypeFor[ApprovalRequired]()

const maxProposalBody = 1 << 20

func (a *API) proposal(ctx huma.Context, c *caller, action string) (Proposal, error) {
	r, _ := humago.Unwrap(ctx)
	var body []byte
	if r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, maxProposalBody+1))
		if err != nil || len(b) > maxProposalBody {
			return Proposal{}, errors.New("body too large")
		}
		body = b
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	op := ctx.Operation()
	params := map[string]string{}
	for _, p := range op.Parameters {
		if p.In == "path" {
			params[p.Name] = ctx.Param(p.Name)
		}
	}
	return Proposal{OperationID: op.OperationID, Action: action, Method: r.Method, Path: r.URL.Path,
		PathParams: params, Body: body, Actor: c.actor(), Token: *c.tok}, nil
}
