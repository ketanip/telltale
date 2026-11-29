package api

import (
	"context"
	"net/http"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// Org is the organisation's settings.
type Org struct {
	Name                  string    `json:"name"`
	Slug                  string    `json:"slug"`
	SlugAliases           []string  `json:"slug_aliases" doc:"Earlier slugs, still accepted by sentry-cli URLs."`
	Timezone              string    `json:"timezone"`
	EventRetentionDays    int       `json:"event_retention_days"`
	ActivityRetentionDays int       `json:"activity_retention_days" doc:"0 = keep forever."`
	AlertThrottleSeconds  int       `json:"alert_throttle_seconds"`
	Require2FA            bool      `json:"require_2fa" doc:"The organisation setting."`
	Require2FAByConfig    bool      `json:"require_2fa_by_config" doc:"Required by telltale.yml (auth.require_2fa or the compliance mode); not editable here."`
	URL                   string    `json:"url" doc:"Public URL from telltale.yml; change it there (read-only, D21)."`
	UpdatedAt             time.Time `json:"updated_at"`
}

func orgOut(o identity.Org) Org {
	al := o.SlugAliases
	if al == nil {
		al = []string{}
	}
	return Org{Name: o.Name, Slug: o.Slug, SlugAliases: al, Timezone: o.Timezone, EventRetentionDays: o.EventRetentionDays,
		ActivityRetentionDays: o.ActivityRetentionDays, AlertThrottleSeconds: o.AlertThrottleSeconds,
		Require2FA: o.Require2FA, Require2FAByConfig: o.Require2FAByConfig, URL: o.URL, UpdatedAt: o.UpdatedAt.UTC()}
}

type orgOutBody struct{ Body Org }

type orgUpdateIn struct {
	Body struct {
		Name                  *string `json:"name,omitempty" maxLength:"100"`
		Slug                  *string `json:"slug,omitempty" maxLength:"50"`
		Timezone              *string `json:"timezone,omitempty" maxLength:"64"`
		EventRetentionDays    *int    `json:"event_retention_days,omitempty"`
		ActivityRetentionDays *int    `json:"activity_retention_days,omitempty"`
		AlertThrottleSeconds  *int    `json:"alert_throttle_seconds,omitempty"`
		Require2FA            *bool   `json:"require_2fa,omitempty"`
	}
}

func (a *API) registerOrg() {
	reg(a, op{id: "get-org", method: http.MethodGet, path: "/org", tag: tagOrg, acc: read(tokens.ScopeOrgRead),
		summary: "Get organisation settings"}, a.getOrg)
	reg(a, op{id: "update-org", method: http.MethodPatch, path: "/org", tag: tagOrg, acc: adminSession(),
		summary: "Change organisation settings", desc: "Admin with a recent re-authentication. A slug change keeps the old slug as an alias.",
		errs: []int{http.StatusBadRequest}}, a.updateOrg)
}

func (a *API) getOrg(ctx context.Context, _ *struct{}) (*orgOutBody, error) {
	o, err := a.d.Identity.GetOrg(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &orgOutBody{Body: orgOut(o)}, nil
}

func (a *API) updateOrg(ctx context.Context, in *orgUpdateIn) (*orgOutBody, error) {
	b := in.Body
	o, err := a.d.Identity.UpdateOrg(ctx, callerFrom(ctx).principal(), identity.OrgUpdate{Name: b.Name, Slug: b.Slug,
		Timezone: b.Timezone, EventRetentionDays: b.EventRetentionDays, ActivityRetentionDays: b.ActivityRetentionDays,
		AlertThrottleSeconds: b.AlertThrottleSeconds, Require2FA: b.Require2FA})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &orgOutBody{Body: orgOut(o)}, nil
}
