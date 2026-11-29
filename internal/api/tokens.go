package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// Token is an API or agent token, never with its secret.
type Token struct {
	ID                 int64      `json:"id"`
	Kind               string     `json:"kind" enum:"api,agent"`
	Name               string     `json:"name"`
	Prefix             string     `json:"prefix" doc:"Public display prefix, e.g. tt_agent_K3QX7M2A"`
	Scopes             []string   `json:"scopes"`
	TrustLevel         string     `json:"trust_level,omitempty" enum:"read_only,approval,full" doc:"Agent tokens only."`
	RateLimitPerMinute int        `json:"rate_limit_per_minute"`
	DailyActionBudget  *int       `json:"daily_action_budget,omitempty" doc:"Agent tokens only."`
	CreatedByUserID    int64      `json:"created_by_user_id"`
	CreatedByName      string     `json:"created_by_name"`
	CreatedAt          *time.Time `json:"created_at,omitempty"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	LastUsedAt         *time.Time `json:"last_used_at,omitempty"`
	RevokedAt          *time.Time `json:"revoked_at,omitempty"`
}

func tokenOut(t tokens.Token) Token {
	sc := make([]string, 0, len(t.Scopes))
	for _, s := range t.Scopes {
		sc = append(sc, string(s))
	}
	created := t.CreatedAt
	return Token{ID: t.ID, Kind: string(t.Kind), Name: t.Name, Prefix: t.Prefix, Scopes: sc, TrustLevel: t.TrustLevel,
		RateLimitPerMinute: t.RateLimitPerMinute, DailyActionBudget: t.DailyActionBudget, CreatedByUserID: t.CreatedByUserID,
		CreatedByName: t.CreatedByName, CreatedAt: tptr(&created), ExpiresAt: tptr(t.ExpiresAt), LastUsedAt: tptr(t.LastUsedAt),
		RevokedAt: tptr(t.RevokedAt)}
}

func tokenFromPrincipal(p tokens.Principal) tokens.Token {
	t := tokens.Token{ID: p.TokenID, Kind: p.Kind, Name: p.Name, Prefix: p.Prefix, Scopes: p.Scopes, TrustLevel: p.TrustLevel,
		RateLimitPerMinute: p.RateLimitPerMinute, CreatedByUserID: p.CreatedByUserID, CreatedByName: p.CreatedByName,
		ExpiresAt: p.ExpiresAt}
	if p.IsAgent() {
		b := p.DailyActionBudget
		t.DailyActionBudget = &b
	}
	return t
}

type listTokensIn struct {
	Kind           string `query:"kind" enum:"api,agent" doc:"Only this kind; empty = both."`
	IncludeRevoked bool   `query:"include_revoked"`
}

type tokensOut struct {
	Body struct {
		Tokens []Token `json:"tokens"`
	}
}

type tokenIDIn struct {
	TokenID int64 `path:"token_id"`
}

type tokenOutBody struct{ Body Token }

type createTokenIn struct {
	Body struct {
		Kind               string     `json:"kind" enum:"api,agent"`
		Name               string     `json:"name" minLength:"1" maxLength:"100" doc:"For agents, the name shown on everything they do."`
		Scopes             []string   `json:"scopes" minItems:"1"`
		TrustLevel         string     `json:"trust_level,omitempty" enum:"read_only,approval,full" doc:"Agents only; default approval (changes need a person's approval)."`
		RateLimitPerMinute int        `json:"rate_limit_per_minute,omitempty" minimum:"0" doc:"Default 600 (API) or 120 (agent)."`
		DailyActionBudget  *int       `json:"daily_action_budget,omitempty" minimum:"0" doc:"Agents only; default 200 actions per day."`
		ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	}
}

// CreatedToken is a new token with its secret, shown once.
type CreatedToken struct {
	Token  Token  `json:"token"`
	Secret string `json:"secret" doc:"The token itself. It is shown only now; store it safely."`
}

type createdTokenOut struct{ Body CreatedToken }

func (a *API) registerTokens() {
	t := tagTokens
	adminTok := access{scope: tokens.ScopeAdmin}
	reg(a, op{id: "list-tokens", method: http.MethodGet, path: "/tokens", tag: t, acc: adminTok,
		summary: "List tokens", desc: "Admins see every token; members see their own. API tokens need the admin scope."},
		a.listTokens)
	reg(a, op{id: "get-token", method: http.MethodGet, path: "/tokens/{token_id}", tag: t, acc: adminTok,
		summary: "Get a token", errs: []int{http.StatusNotFound}}, a.getToken)
	reg(a, op{id: "create-token", method: http.MethodPost, path: "/tokens", tag: t, acc: sessionOnly(), status: http.StatusCreated,
		summary: "Create an API or agent token (secret shown once)",
		desc:    "Needs a recent re-authentication, so only a signed-in person can create tokens. Members cannot grant the admin scope.",
		errs:    []int{http.StatusBadRequest}}, a.createToken)
	reg(a, op{id: "revoke-token", method: http.MethodDelete, path: "/tokens/{token_id}", tag: t,
		acc: access{scope: tokens.ScopeAdmin, action: "token.revoke"}, status: http.StatusNoContent,
		summary: "Revoke a token (it stops working at once)",
		desc:    "Admins revoke any token, members their own. Agents never revoke tokens.", errs: []int{http.StatusNotFound}}, a.revokeToken)
}

// canSee: admins and admin-scope API tokens see every token; members only the ones they created.
func canSee(c *caller, t tokens.Token) bool {
	if c.tok != nil || c.isAdmin() {
		return true
	}
	return c.sess != nil && t.CreatedByUserID == c.sess.User.ID
}

func (a *API) listTokens(ctx context.Context, in *listTokensIn) (*tokensOut, error) {
	c := callerFrom(ctx)
	ts, err := a.d.Tokens.List(ctx, tokens.Kind(in.Kind), in.IncludeRevoked)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &tokensOut{}
	out.Body.Tokens = []Token{}
	for _, t := range ts {
		if canSee(c, t) {
			out.Body.Tokens = append(out.Body.Tokens, tokenOut(t))
		}
	}
	return out, nil
}

func (a *API) getToken(ctx context.Context, in *tokenIDIn) (*tokenOutBody, error) {
	t, err := a.d.Tokens.Get(ctx, in.TokenID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	if !canSee(callerFrom(ctx), t) {
		return nil, problem(http.StatusNotFound, "not_found", "not found")
	}
	return &tokenOutBody{Body: tokenOut(t)}, nil
}

func (a *API) createToken(ctx context.Context, in *createTokenIn) (*createdTokenOut, error) {
	c := callerFrom(ctx)
	b := in.Body
	scopes := make([]tokens.Scope, 0, len(b.Scopes))
	for _, s := range b.Scopes {
		scopes = append(scopes, tokens.Scope(s))
	}
	if !c.isAdmin() && slices.Contains(scopes, tokens.ScopeAdmin) {
		return nil, problem(http.StatusForbidden, "admin_required", "only admins can create tokens with the admin scope")
	}
	var reauth time.Time
	if r := c.sess.ReauthAt; r != nil {
		reauth = *r
	}
	cr, err := a.d.Tokens.Create(ctx, tokens.Creator{UserID: c.sess.User.ID, Name: c.sess.User.Username, Via: activity.ViaUI,
		ReauthAt: reauth}, tokens.CreateInput{Kind: tokens.Kind(b.Kind), Name: b.Name, Scopes: scopes, TrustLevel: b.TrustLevel,
		RateLimitPerMinute: b.RateLimitPerMinute, DailyActionBudget: b.DailyActionBudget, ExpiresAt: b.ExpiresAt})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &createdTokenOut{Body: CreatedToken{Token: tokenOut(cr.Token), Secret: cr.Secret}}, nil
}

func (a *API) revokeToken(ctx context.Context, in *tokenIDIn) (*noContent, error) {
	c := callerFrom(ctx)
	t, err := a.d.Tokens.Get(ctx, in.TokenID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	if !canSee(c, t) {
		return nil, problem(http.StatusNotFound, "not_found", "not found")
	}
	if err := a.d.Tokens.Revoke(ctx, c.actor(), in.TokenID); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}
