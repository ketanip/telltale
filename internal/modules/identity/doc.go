// Package identity owns people, sign-in and the organisation: users and roles, server-side sessions,
// passwords (Argon2id), TOTP two-factor with recovery codes, sign-in throttling and lockout, re-authentication
// ("sudo"), organisation settings and branding (D3, D17, D21, D24, D25, D26, D29). API and agent tokens live
// in the identity/tokens sub-package.
//
// Service (New) is the single entry point; it is HTTP-agnostic. Every write runs in one db.Write transaction
// with its activity_log row (D18). Permission checks happen in the service: admin role (Principal.IsAdmin)
// and, for sensitive actions, a re-authentication less than ReauthWindow old (roles, deactivation, password
// resets, 2FA resets and changes, organisation settings, branding). A sign-in counts as a re-authentication.
//
// Flow: SignIn (username + password) → a session, or a challenge when the user has TOTP → CompleteSignIn
// (TOTP code or recovery code) → a session. The session token goes into the cookie (CookieConfig.Set); only
// its SHA-256 is stored. Authenticate validates it against the absolute lifetime and the idle timeout
// (auth.session_lifetime, auth.idle_timeout). A session can be restricted (Session.Restriction): forced
// password change, or 2FA setup when it is required (auth.require_2fa or the organisation's require_2fa).
//
// Secrets at rest: TOTP secrets are AES-256-GCM encrypted, and recovery codes HMAC-hashed, with keys derived
// from the 32-byte master key in auth.secret_key_file (default data_dir/secret.key, created 0600 on first
// start by LoadOrCreateSecretKey). Back the key file up with the database: without it every TOTP must be
// reset (ResetTOTP) and recovery codes stop working. Passwords and session tokens do not depend on it.
//
// First start: Bootstrap creates `admin` with a one-time password printed once at WARN. Offline recovery:
// `telltale admin reset-password [user]` (ResetPasswordOffline).
//
// HTTP helpers (httpauth.go): NewCookieConfig, CSRF / CheckOrigin, SessionMiddleware, RequireSession,
// IPAllowlist, ClientIP. Routes are mounted by the management API (task 5.4).
package identity
