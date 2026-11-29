package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/platform/activity"
)

// ---- shared types ---------------------------------------------------------------------------------------

type noContent struct{}

// User is a person as the API shows them.
type User struct {
	ID                 int64      `json:"id"`
	Username           string     `json:"username"`
	DisplayName        string     `json:"display_name"`
	Email              string     `json:"email,omitempty"`
	Role               string     `json:"role" enum:"admin,member"`
	Active             bool       `json:"active"`
	MustChangePassword bool       `json:"must_change_password"`
	TOTPEnabled        bool       `json:"totp_enabled"`
	DisabledAt         *time.Time `json:"disabled_at,omitempty"`
	LastSignInAt       *time.Time `json:"last_sign_in_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

func userOut(u identity.User) User {
	return User{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Email: u.Email, Role: string(u.Role),
		Active: u.Active(), MustChangePassword: u.MustChangePassword, TOTPEnabled: u.TOTPEnabled,
		DisabledAt: tptr(u.DisabledAt), LastSignInAt: tptr(u.LastSignInAt), CreatedAt: u.CreatedAt.UTC()}
}

// ---- bodies ---------------------------------------------------------------------------------------------

type signInIn struct {
	Body struct {
		Username string `json:"username" minLength:"1" maxLength:"100"`
		Password string `json:"password" minLength:"1" maxLength:"1024"`
	}
}

// SignInResult says whether the person is signed in or must enter a second factor.
type SignInResult struct {
	Status           string     `json:"status" enum:"signed_in,two_factor_required" doc:"signed_in: the session cookie is set. two_factor_required: send the challenge with a TOTP or recovery code to complete-sign-in."`
	Challenge        string     `json:"challenge,omitempty"`
	ChallengeExpires *time.Time `json:"challenge_expires_at,omitempty"`
	SessionExpires   *time.Time `json:"session_expires_at,omitempty"`
}

type signInOut struct{ Body SignInResult }

type completeSignInIn struct {
	Body struct {
		Challenge string `json:"challenge" minLength:"1"`
		Code      string `json:"code" minLength:"1" maxLength:"64" doc:"6-digit TOTP code or a recovery code"`
	}
}

// WhoAmI describes the caller: a signed-in person or a token.
type WhoAmI struct {
	Kind              string     `json:"kind" enum:"session,api_token,agent_token"`
	User              *User      `json:"user,omitempty"`
	Restriction       string     `json:"restriction,omitempty" enum:"password_change,2fa_setup" doc:"What the person must do before anything else."`
	ReauthUntil       *time.Time `json:"reauth_until,omitempty" doc:"Sensitive actions are allowed until then (re-authentication)."`
	SessionExpires    *time.Time `json:"session_expires_at,omitempty"`
	TwoFactorRequired bool       `json:"two_factor_required"`
	Token             *Token     `json:"token,omitempty"`
	Via               string     `json:"via"`
}

type whoAmIOut struct{ Body WhoAmI }

type changePasswordIn struct {
	Body struct {
		Current string `json:"current_password" minLength:"1" maxLength:"1024"`
		New     string `json:"new_password" minLength:"1" maxLength:"1024"`
	}
}

type reauthIn struct {
	Body struct {
		Password string `json:"password" minLength:"1" maxLength:"1024"`
		Code     string `json:"code,omitempty" maxLength:"64" doc:"TOTP or recovery code, when two-factor is on"`
	}
}

type reauthOut struct {
	Body struct {
		ReauthUntil time.Time `json:"reauth_until"`
	}
}

type totpSetupOut struct {
	Body struct {
		Secret string `json:"secret" doc:"Base32 secret for manual entry"`
		URL    string `json:"otpauth_url" doc:"otpauth:// URL for the QR code"`
		Issuer string `json:"issuer"`
	}
}

type codeIn struct {
	Body struct {
		Code string `json:"code" minLength:"1" maxLength:"64"`
	}
}

type recoveryCodesOut struct {
	Body struct {
		Codes []string `json:"recovery_codes" doc:"Shown once; store them safely."`
	}
}

type recoveryCountOut struct {
	Body struct {
		Remaining int `json:"remaining"`
	}
}

// SessionInfo is one of a person's live sessions.
type SessionInfo struct {
	ID         string    `json:"id"`
	Current    bool      `json:"current"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	IP         string    `json:"ip,omitempty"`
	UserAgent  string    `json:"user_agent,omitempty"`
}

type sessionsOut struct {
	Body struct {
		Sessions []SessionInfo `json:"sessions"`
	}
}

type sessionIDIn struct {
	SessionID string `path:"session_id"`
}

type profileIn struct {
	Body struct {
		DisplayName *string `json:"display_name,omitempty" maxLength:"100"`
		Email       *string `json:"email,omitempty" maxLength:"254" doc:"empty clears it"`
	}
}

type userOutBody struct{ Body User }

// ---- operations -----------------------------------------------------------------------------------------

func (a *API) registerAuth() {
	t := tagAuth
	reg(a, op{id: "sign-in", method: http.MethodPost, path: "/auth/sign-in", tag: t, acc: pub(),
		summary: "Sign in with username and password",
		desc:    "Sets the session cookie, or returns a challenge when the person has two-factor on. Locked accounts get 429 with Retry-After.",
		errs:    []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests}},
		a.signIn)
	reg(a, op{id: "complete-sign-in", method: http.MethodPost, path: "/auth/sign-in/complete", tag: t, acc: pub(),
		summary: "Finish sign-in with a TOTP or recovery code",
		errs:    []int{http.StatusUnauthorized, http.StatusTooManyRequests}},
		a.completeSignIn)
	reg(a, op{id: "sign-out", method: http.MethodPost, path: "/auth/sign-out", tag: t, acc: sessionRestricted(),
		status: http.StatusNoContent, summary: "Sign out (end this session)"}, a.signOut)
	reg(a, op{id: "whoami", method: http.MethodGet, path: "/auth/whoami", tag: t,
		acc:     access{allowRestricted: true, anyToken: true},
		summary: "Who am I: the signed-in person (with any restriction) or the token"}, a.whoAmI)
	reg(a, op{id: "change-password", method: http.MethodPost, path: "/auth/password", tag: t, acc: sessionRestricted(),
		status: http.StatusNoContent, summary: "Change my password",
		desc: "Clears a forced change and signs out every other session.", errs: []int{http.StatusBadRequest}},
		a.changePassword)
	reg(a, op{id: "reauthenticate", method: http.MethodPost, path: "/auth/reauthenticate", tag: t, acc: sessionOnly(),
		summary: "Confirm my password (and code) for sensitive actions",
		desc:    "Sensitive actions (tokens, roles, org settings, branding, privacy requests) are allowed for 10 minutes after.",
		errs:    []int{http.StatusTooManyRequests}}, a.reauthenticate)
	reg(a, op{id: "update-my-profile", method: http.MethodPatch, path: "/auth/profile", tag: t, acc: sessionOnly(),
		summary: "Change my display name or e-mail"}, a.updateProfile)
	reg(a, op{id: "begin-totp-setup", method: http.MethodPost, path: "/auth/totp/setup", tag: t, acc: sessionRestricted(),
		summary: "Start two-factor setup", desc: "Needs a recent sign-in or re-authentication."}, a.beginTOTP)
	reg(a, op{id: "confirm-totp-setup", method: http.MethodPost, path: "/auth/totp/confirm", tag: t, acc: sessionRestricted(),
		summary: "Turn two-factor on with a code from the app; returns recovery codes once",
		errs:    []int{http.StatusBadRequest, http.StatusConflict}}, a.confirmTOTP)
	reg(a, op{id: "disable-totp", method: http.MethodDelete, path: "/auth/totp", tag: t, acc: sessionOnly(),
		status: http.StatusNoContent, summary: "Turn two-factor off", errs: []int{http.StatusConflict}}, a.disableTOTP)
	reg(a, op{id: "regenerate-recovery-codes", method: http.MethodPost, path: "/auth/recovery-codes", tag: t, acc: sessionOnly(),
		summary: "Replace my recovery codes (shown once)", errs: []int{http.StatusConflict}}, a.regenerateCodes)
	reg(a, op{id: "count-recovery-codes", method: http.MethodGet, path: "/auth/recovery-codes", tag: t, acc: sessionOnly(),
		summary: "How many recovery codes I have left"}, a.countCodes)
	reg(a, op{id: "list-my-sessions", method: http.MethodGet, path: "/auth/sessions", tag: t, acc: sessionOnly(),
		summary: "List my live sessions"}, a.listSessions)
	reg(a, op{id: "revoke-my-session", method: http.MethodDelete, path: "/auth/sessions/{session_id}", tag: t, acc: sessionOnly(),
		status: http.StatusNoContent, summary: "End one of my sessions", errs: []int{http.StatusNotFound}}, a.revokeSession)
}

func (a *API) signIn(ctx context.Context, in *signInIn) (*signInOut, error) {
	c := callerFrom(ctx)
	res, err := a.d.Identity.SignIn(ctx, identity.SignInRequest{Username: in.Body.Username, Password: in.Body.Password,
		IP: a.clientIP(c.r).String(), UserAgent: c.r.UserAgent()})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	if res.Session != nil {
		a.cookie.Set(c.w, *res.Session)
		exp := res.Session.ExpiresAt.UTC()
		return &signInOut{Body: SignInResult{Status: "signed_in", SessionExpires: &exp}}, nil
	}
	exp := res.ChallengeExpires.UTC()
	return &signInOut{Body: SignInResult{Status: "two_factor_required", Challenge: res.Challenge, ChallengeExpires: &exp}}, nil
}

func (a *API) completeSignIn(ctx context.Context, in *completeSignInIn) (*signInOut, error) {
	c := callerFrom(ctx)
	ns, err := a.d.Identity.CompleteSignIn(ctx, in.Body.Challenge, in.Body.Code, a.clientIP(c.r).String(), c.r.UserAgent())
	if err != nil {
		if errors.Is(err, identity.ErrInvalidCode) {
			return nil, problem(http.StatusUnauthorized, "invalid_code", message(err))
		}
		return nil, a.fail(ctx, err)
	}
	a.cookie.Set(c.w, ns)
	exp := ns.ExpiresAt.UTC()
	return &signInOut{Body: SignInResult{Status: "signed_in", SessionExpires: &exp}}, nil
}

func (a *API) signOut(ctx context.Context, _ *struct{}) (*noContent, error) {
	c := callerFrom(ctx)
	if err := a.d.Identity.SignOut(ctx, c.sess); err != nil {
		return nil, a.fail(ctx, err)
	}
	a.cookie.Clear(c.w)
	return &noContent{}, nil
}

func (a *API) whoAmI(ctx context.Context, _ *struct{}) (*whoAmIOut, error) {
	c := callerFrom(ctx)
	if c.tok != nil {
		t := tokenOut(tokenFromPrincipal(*c.tok))
		kind := "api_token"
		if c.tok.IsAgent() {
			kind = "agent_token"
		}
		w := WhoAmI{Kind: kind, Token: &t, Via: c.via}
		if !c.tok.IsAgent() {
			if u, err := a.d.Identity.GetUser(ctx, c.tok.CreatedByUserID); err == nil {
				uo := userOut(u)
				w.User = &uo
			}
		}
		return &whoAmIOut{Body: w}, nil
	}
	s := c.sess
	u := userOut(s.User)
	req, err := a.d.Identity.TwoFactorRequired(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	ru := s.ReauthUntil()
	exp := s.ExpiresAt.UTC()
	return &whoAmIOut{Body: WhoAmI{Kind: "session", User: &u, Restriction: s.Restriction(), ReauthUntil: tptr(&ru),
		SessionExpires: &exp, TwoFactorRequired: req, Via: activity.ViaUI}}, nil
}

func (a *API) changePassword(ctx context.Context, in *changePasswordIn) (*noContent, error) {
	if err := a.d.Identity.ChangePassword(ctx, callerFrom(ctx).sess, in.Body.Current, in.Body.New); err != nil {
		if errors.Is(err, identity.ErrInvalidCredentials) {
			return nil, problem(http.StatusBadRequest, "invalid_credentials", "the current password is wrong")
		}
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) reauthenticate(ctx context.Context, in *reauthIn) (*reauthOut, error) {
	c := callerFrom(ctx)
	if err := a.d.Identity.Reauthenticate(ctx, c.sess, in.Body.Password, in.Body.Code, a.clientIP(c.r).String()); err != nil {
		if errors.Is(err, identity.ErrInvalidCredentials) {
			return nil, problem(http.StatusForbidden, "invalid_credentials", "wrong password or code")
		}
		return nil, a.fail(ctx, err)
	}
	out := &reauthOut{}
	out.Body.ReauthUntil = c.sess.ReauthUntil().UTC()
	return out, nil
}

func (a *API) updateProfile(ctx context.Context, in *profileIn) (*userOutBody, error) {
	c := callerFrom(ctx)
	u, err := a.d.Identity.UpdateProfile(ctx, c.principal(), c.sess.User.ID,
		identity.ProfileUpdate{DisplayName: in.Body.DisplayName, Email: in.Body.Email})
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &userOutBody{Body: userOut(u)}, nil
}

func (a *API) beginTOTP(ctx context.Context, _ *struct{}) (*totpSetupOut, error) {
	st, err := a.d.Identity.BeginTOTPSetup(ctx, callerFrom(ctx).sess)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &totpSetupOut{}
	out.Body.Secret, out.Body.URL, out.Body.Issuer = st.Secret, st.URL, st.Issuer
	return out, nil
}

func (a *API) confirmTOTP(ctx context.Context, in *codeIn) (*recoveryCodesOut, error) {
	codes, err := a.d.Identity.ConfirmTOTPSetup(ctx, callerFrom(ctx).sess, in.Body.Code)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &recoveryCodesOut{}
	out.Body.Codes = codes
	return out, nil
}

func (a *API) disableTOTP(ctx context.Context, _ *struct{}) (*noContent, error) {
	if err := a.d.Identity.DisableTOTP(ctx, callerFrom(ctx).sess); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) regenerateCodes(ctx context.Context, _ *struct{}) (*recoveryCodesOut, error) {
	codes, err := a.d.Identity.RegenerateRecoveryCodes(ctx, callerFrom(ctx).sess)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &recoveryCodesOut{}
	out.Body.Codes = codes
	return out, nil
}

func (a *API) countCodes(ctx context.Context, _ *struct{}) (*recoveryCountOut, error) {
	n, err := a.d.Identity.RecoveryCodesLeft(ctx, callerFrom(ctx).sess.User.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &recoveryCountOut{}
	out.Body.Remaining = n
	return out, nil
}

func (a *API) listSessions(ctx context.Context, _ *struct{}) (*sessionsOut, error) {
	c := callerFrom(ctx)
	list, err := a.d.Identity.ListSessions(ctx, c.principal(), c.sess.User.ID)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	out := &sessionsOut{}
	out.Body.Sessions = make([]SessionInfo, 0, len(list))
	for _, s := range list {
		out.Body.Sessions = append(out.Body.Sessions, SessionInfo{ID: s.ID, Current: s.ID == c.sess.ID,
			CreatedAt: s.CreatedAt.UTC(), LastSeenAt: s.LastSeenAt.UTC(), ExpiresAt: s.ExpiresAt.UTC(), IP: s.IP, UserAgent: s.UserAgent})
	}
	return out, nil
}

func (a *API) revokeSession(ctx context.Context, in *sessionIDIn) (*noContent, error) {
	c := callerFrom(ctx)
	if err := a.d.Identity.RevokeSession(ctx, c.principal(), c.sess.User.ID, in.SessionID); err != nil {
		return nil, a.fail(ctx, err)
	}
	if in.SessionID == c.sess.ID {
		a.cookie.Clear(c.w)
	}
	return &noContent{}, nil
}
