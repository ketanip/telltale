package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/errortracker/retention"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/platform/config"
)

// ModeDefaults are the default values of one compliance mode (D29). Durations are in seconds; 0 means
// no limit / no requirement.
type ModeDefaults struct {
	Mode                     string   `json:"mode" enum:"none,gdpr,hipaa,strict"`
	ScrubbingRequired        bool     `json:"scrubbing_required"`
	RuleSets                 []string `json:"rule_sets"`
	IP                       string   `json:"ip" enum:"keep,anonymize,drop"`
	Removals                 []string `json:"removals" doc:"Fields ingest removes in this mode."`
	BackupEncryptionRequired bool     `json:"backup_encryption_required"`
	TwoFactorRequired        bool     `json:"two_factor_required"`
	MaxIdleSignOutSeconds    int64    `json:"max_idle_sign_out_seconds"`
	MaxSessionLifetimeSecs   int64    `json:"max_session_lifetime_seconds"`
	MinPasswordLength        int      `json:"min_password_length"`
	MaxEventRetentionSeconds int64    `json:"max_event_retention_seconds"`
}

func modeDefaults(f config.ComplianceFloor) ModeDefaults {
	nn := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	return ModeDefaults{Mode: f.Mode, ScrubbingRequired: f.ScrubbingRequired, RuleSets: nn(f.RuleSets), IP: f.IP,
		Removals: nn(f.Removals), BackupEncryptionRequired: f.BackupEncryptionRequired, TwoFactorRequired: f.TwoFactorRequired,
		MaxIdleSignOutSeconds: secs(f.MaxIdleSignOut), MaxSessionLifetimeSecs: secs(f.MaxSessionLifetime),
		MinPasswordLength: f.MinPasswordLength, MaxEventRetentionSeconds: secs(f.MaxEventRetention)}
}

func secs(d time.Duration) int64 { return int64(d / time.Second) }

// EffectiveSettings are the values in force now (from telltale.yml, after the mode's defaults).
type EffectiveSettings struct {
	ScrubbingEnabled       bool     `json:"scrubbing_enabled"`
	RuleSets               []string `json:"rule_sets"`
	IP                     string   `json:"ip"`
	Require2FA             bool     `json:"require_2fa"`
	IdleTimeoutSeconds     int64    `json:"idle_timeout_seconds"`
	SessionLifetimeSeconds int64    `json:"session_lifetime_seconds"`
	MinPasswordLength      int      `json:"min_password_length"`
}

// DataMode is the active compliance mode, the defaults of every mode and what this install customised.
type DataMode struct {
	Mode       string            `json:"mode" enum:"none,gdpr,hipaa,strict"`
	Customised []string          `json:"customised" doc:"Settings that differ from the mode's defaults (D29: never silent)."`
	Effective  EffectiveSettings `json:"effective"`
	Modes      []ModeDefaults    `json:"modes" doc:"Every mode's defaults, loosest first."`
	ConfigFile string            `json:"config_file" doc:"Where to change it: compliance.mode in telltale.yml."`
}

type dataModeOut struct{ Body DataMode }

type subjectIn struct {
	Body struct {
		Identifiers []string `json:"identifiers" minItems:"1" maxItems:"20" doc:"End-user ids, e-mail addresses, usernames or IP addresses, in any mix."`
	}
}

// EraseResult is what an erasure deleted.
type EraseResult struct {
	EventsDeleted     int64 `json:"events_deleted"`
	IssueUsersDeleted int64 `json:"issue_users_deleted"`
	IssuesAdjusted    int64 `json:"issues_adjusted"`
}

type eraseOut struct{ Body EraseResult }

func (a *API) registerCompliance() {
	t := tagCompliance
	reg(a, op{id: "get-data-mode", method: http.MethodGet, path: "/data-mode", tag: t, acc: read(tokens.ScopeOrgRead),
		summary: "The active data mode, every mode's defaults and what is customised"}, a.dataMode)
	reg(a, op{id: "erase-end-user", method: http.MethodPost, path: "/privacy/erase", tag: t, acc: adminSession(),
		summary: "Erase an end user's events across all projects (GDPR erasure)",
		desc:    "Admin with a recent re-authentication. Recorded with counts, never the identifiers.",
		errs:    []int{http.StatusBadRequest}}, a.erase)
	reg(a, op{id: "export-end-user", method: http.MethodPost, path: "/privacy/export", tag: t, acc: adminSession(),
		summary: "Export an end user's events across all projects as NDJSON (GDPR access request)",
		desc:    "Admin with a recent re-authentication. Recorded with the count, never the identifiers.",
		errs:    []int{http.StatusBadRequest}}, a.export)
}

func (a *API) dataMode(ctx context.Context, _ *struct{}) (*dataModeOut, error) {
	cfg := a.d.Config
	out := DataMode{Mode: cfg.Compliance.Mode, Customised: slices.Clone(cfg.Compliance.Customised), ConfigFile: cfg.Path()}
	if out.Customised == nil {
		out.Customised = []string{}
	}
	for _, m := range config.ComplianceModes {
		if f, ok := config.ComplianceFloors(m); ok {
			out.Modes = append(out.Modes, modeDefaults(f))
		}
	}
	s := cfg.Privacy.Scrubbing
	rs := slices.Clone(s.RuleSets)
	if rs == nil || !s.On() {
		rs = []string{}
	}
	out.Effective = EffectiveSettings{ScrubbingEnabled: s.On(), RuleSets: rs, IP: s.IP,
		Require2FA: cfg.Auth.Require2FA != nil && *cfg.Auth.Require2FA, IdleTimeoutSeconds: secs(cfg.Auth.IdleTimeout),
		SessionLifetimeSeconds: secs(cfg.Auth.SessionLifetime), MinPasswordLength: cfg.Auth.MinPasswordLength}
	return &dataModeOut{Body: out}, nil
}

// sudo refuses privacy requests without a recent re-authentication (D24). The Eraser does not check it
// itself, so the API does.
func (a *API) sudo(ctx context.Context) error {
	c := callerFrom(ctx)
	if c.sess == nil || !c.sess.ReauthUntil().After(a.clk.Now()) {
		return problem(http.StatusForbidden, "reauth_required", "confirm your password to continue")
	}
	return nil
}

func (a *API) erase(ctx context.Context, in *subjectIn) (*eraseOut, error) {
	if err := a.sudo(ctx); err != nil {
		return nil, err
	}
	res, err := a.d.Eraser.Erase(ctx, callerFrom(ctx).actor(), retention.Subject{Identifiers: in.Body.Identifiers})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &eraseOut{Body: EraseResult(res)}, nil
}

func (a *API) export(ctx context.Context, in *subjectIn) (*huma.StreamResponse, error) {
	if err := a.sudo(ctx); err != nil {
		return nil, err
	}
	subject := retention.Subject{Identifiers: in.Body.Identifiers}
	if _, err := subject.Hashes(); err != nil {
		return nil, a.fail(ctx, err)
	}
	actor := callerFrom(ctx).actor()
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", "application/x-ndjson")
		hctx.SetHeader("Content-Disposition", `attachment; filename="telltale-end-user-export.ndjson"`)
		if _, err := a.d.Eraser.Export(hctx.Context(), actor, subject, hctx.BodyWriter()); err != nil {
			a.log.ErrorContext(hctx.Context(), "api: end-user export failed", "err", err)
		}
	}}, nil
}
