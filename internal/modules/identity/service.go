package identity

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

// Errors. Handlers map them to HTTP statuses (task 5.4); every message is safe to show the person.
var (
	ErrNotFound               = errors.New("identity: not found")
	ErrInvalid                = errors.New("identity: invalid input")
	ErrUsernameTaken          = errors.New("identity: username already in use")
	ErrEmailTaken             = errors.New("identity: e-mail already in use")
	ErrWeakPassword           = errors.New("identity: password does not meet the policy")
	ErrInvalidCredentials     = errors.New("identity: wrong username or password")
	ErrUserDisabled           = errors.New("identity: this account is deactivated")
	ErrLocked                 = errors.New("identity: too many failed attempts, try again later")
	ErrForbidden              = errors.New("identity: not allowed")
	ErrReauthRequired         = errors.New("identity: confirm your password to continue")
	ErrSessionInvalid         = errors.New("identity: session expired or signed out")
	ErrChallengeInvalid       = errors.New("identity: sign-in step expired, start again")
	ErrInvalidCode            = errors.New("identity: wrong or already used code")
	ErrTOTPAlreadyEnabled     = errors.New("identity: two-factor authentication is already on")
	ErrTOTPNotEnabled         = errors.New("identity: two-factor authentication is not on")
	ErrTOTPSetupNotStarted    = errors.New("identity: start two-factor setup first")
	ErrTwoFactorRequired      = errors.New("identity: two-factor authentication is required for everyone")
	ErrLastAdmin              = errors.New("identity: at least one active admin must remain")
	ErrPasswordChangeRequired = errors.New("identity: choose a new password first")
	ErrTwoFactorSetupRequired = errors.New("identity: set up two-factor authentication first")
)

// LockedError is returned while a username or address is locked out. errors.Is(err, ErrLocked) holds.
type LockedError struct{ Until time.Time }

func (e *LockedError) Error() string { return ErrLocked.Error() }

// Unwrap makes errors.Is(err, ErrLocked) work.
func (e *LockedError) Unwrap() error { return ErrLocked }

// RetryAfter is how long until the lock ends, at now.
func (e *LockedError) RetryAfter(now time.Time) time.Duration {
	if d := e.Until.Sub(now); d > 0 {
		return d
	}
	return 0
}

// Role is a user's role (D3): admin or member.
type Role string

// Roles.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

func (r Role) valid() bool { return r == RoleAdmin || r == RoleMember }

// ReauthWindow is how long a re-authentication ("sudo") lasts (D24).
const ReauthWindow = 10 * time.Minute

// Policy holds the auth settings the service enforces, from telltale.yml `auth:` (PolicyFromConfig).
type Policy struct {
	MinPasswordLength     int
	IdleTimeout           time.Duration
	SessionLifetime       time.Duration
	Require2FA            bool // auth.require_2fa; the organisation's require_2fa can also turn it on
	MaxFailedSignIns      int
	MaxFailedSignInsPerIP int
	LockoutDuration       time.Duration
}

// PolicyFromConfig maps the loaded `auth:` section (defaults already applied) onto a Policy.
func PolicyFromConfig(a config.Auth) Policy {
	return Policy{
		MinPasswordLength:     a.MinPasswordLength,
		IdleTimeout:           a.IdleTimeout,
		SessionLifetime:       a.SessionLifetime,
		Require2FA:            a.TwoFactorRequired(),
		MaxFailedSignIns:      a.MaxFailedSignIns,
		MaxFailedSignInsPerIP: a.MaxFailedSignInsPerIP,
		LockoutDuration:       a.LockoutDuration,
	}
}

// Deps are the service's dependencies.
type Deps struct {
	DB     *db.DB
	Clock  clock.Clock  // nil = system clock
	Logger *slog.Logger // nil = slog.Default()
	Keys   *Keys        // from NewKeys(LoadOrCreateSecretKey(cfg.AuthSecretKeyPath()))
	Policy Policy
	// BaseURL is config.BaseURL(): shown read-only in organisation settings (D21).
	BaseURL string
	// Argon2 overrides the password hash cost (tests only); nil = DefaultArgon2.
	Argon2 *Argon2Params
}

// Service owns users, sessions, sign-in, 2FA, organisation settings and branding. Every write goes through
// db.Write and records its activity_log row in the same transaction (D18). Permission checks (admin role,
// re-authentication) happen here, so the UI, API, CLI and MCP share them.
type Service struct {
	db      *db.DB
	clock   clock.Clock
	log     *slog.Logger
	keys    *Keys
	policy  Policy
	baseURL string
	argon   Argon2Params

	dummyOnce sync.Once
	dummy     string // hash verified for unknown usernames, so timing does not reveal which exist

	userHooks []func(userID int64) // called after a user is deactivated or reactivated (token caches)
}

// New returns the identity service.
func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Keys == nil {
		return nil, errors.New("identity: DB and Keys are required")
	}
	p := d.Policy
	if p.MinPasswordLength < 1 || p.IdleTimeout <= 0 || p.SessionLifetime <= 0 || p.MaxFailedSignIns < 1 ||
		p.MaxFailedSignInsPerIP < 1 || p.LockoutDuration <= 0 {
		return nil, fmt.Errorf("identity: incomplete policy %+v (use PolicyFromConfig)", p)
	}
	s := &Service{db: d.DB, clock: d.Clock, log: d.Logger, keys: d.Keys, policy: p, baseURL: d.BaseURL, argon: DefaultArgon2}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if d.Argon2 != nil {
		s.argon = *d.Argon2
	}
	return s, nil
}

// Policy returns the enforced policy.
func (s *Service) Policy() Policy { return s.policy }

func (s *Service) now() time.Time { return s.clock.Now() }

func (s *Service) dummyHash() string {
	s.dummyOnce.Do(func() {
		h, err := HashPassword(NewTempPassword(), s.argon)
		if err != nil {
			panic(err)
		}
		s.dummy = h
	})
	return s.dummy
}

// Principal is who is acting: a signed-in user (from a Session) or the system (CLI, bootstrap). The actor of
// every activity entry comes from it, never from a request body (D18).
type Principal struct {
	UserID      int64
	Username    string
	Role        Role
	Via         string    // activity.ViaUI, ViaAPI, ViaMCP, ViaCLI
	ReauthUntil time.Time // zero = not re-authenticated
	// Restricted is set from a session that must first change its password or set up 2FA
	// (Session.RestrictionError); such a principal is refused by every admin and sensitive action.
	Restricted error
	system     string
}

// SystemPrincipal acts as the system named name (e.g. "cli"): admin rights, always re-authenticated. Only the
// ops commands and startup use it.
func SystemPrincipal(name string) Principal { return Principal{Role: RoleAdmin, system: name} }

// IsSystem reports whether p is a system principal.
func (p Principal) IsSystem() bool { return p.system != "" }

// IsAdmin reports whether p has the admin role.
func (p Principal) IsAdmin() bool { return p.Role == RoleAdmin }

// Actor is the activity actor of p.
func (p Principal) Actor() activity.Actor {
	if p.system != "" {
		return activity.SystemActor(p.system)
	}
	return activity.UserActor(p.UserID, p.Username, p.Via)
}

func (s *Service) requireAdmin(p Principal) error {
	if p.Restricted != nil {
		return p.Restricted
	}
	if !p.IsAdmin() {
		return ErrForbidden
	}
	if !p.IsSystem() && p.UserID == 0 {
		return ErrForbidden
	}
	return nil
}

func (s *Service) requireReauth(p Principal) error {
	if p.IsSystem() {
		return nil
	}
	if p.Restricted != nil && !errors.Is(p.Restricted, ErrTwoFactorSetupRequired) {
		return p.Restricted // 2FA setup itself needs a recent sign-in, so that restriction is let through here
	}
	if p.ReauthUntil.IsZero() || !s.now().Before(p.ReauthUntil) {
		return ErrReauthRequired
	}
	return nil
}

func (s *Service) requireAdminReauth(p Principal) error {
	if err := s.requireAdmin(p); err != nil {
		return err
	}
	return s.requireReauth(p)
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMs(v int64) time.Time { return time.UnixMilli(v).UTC() }

func optTime(v *int64) *time.Time {
	if v == nil {
		return nil
	}
	t := fromMs(*v)
	return &t
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
