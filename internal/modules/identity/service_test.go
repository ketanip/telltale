package identity

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
)

var ctx = context.Background()

type bunTx = bun.Tx

// fastArgon keeps tests quick; TestArgon2HashVerify covers the real parameters.
var fastArgon = Argon2Params{MemoryKiB: 64, Iterations: 1, Parallelism: 1, SaltLen: 16, KeyLen: 32}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type env struct {
	svc *Service
	db  *db.DB
	clk *clock.Fake
	log *syncBuf
}

func testPolicy() Policy {
	return Policy{MinPasswordLength: 10, IdleTimeout: 15 * time.Minute, SessionLifetime: time.Hour,
		MaxFailedSignIns: 5, MaxFailedSignInsPerIP: 8, LockoutDuration: 15 * time.Minute}
}

func newEnv(t *testing.T, mut ...func(*Policy)) *env {
	t.Helper()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "data"), config.DefaultDatabase())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	keys, err := NewKeys(bytes.Repeat([]byte{42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	p := testPolicy()
	for _, m := range mut {
		m(&p)
	}
	e := &env{db: d, clk: clock.NewFake(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)), log: &syncBuf{}}
	e.svc, err = New(Deps{DB: d, Clock: e.clk, Logger: slog.New(slog.NewTextHandler(e.log, nil)), Keys: keys,
		Policy: p, BaseURL: "https://telltale.example.com", Argon2: &fastArgon})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) count(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM activity_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var cli = SystemPrincipal("cli")

// user creates a user and sets a known password through the forced-change flow.
func (e *env) user(t *testing.T, name string, role Role, password string) User {
	t.Helper()
	u, temp, err := e.svc.CreateUser(ctx, cli, NewUser{Username: name, Role: role})
	if err != nil {
		t.Fatal(err)
	}
	sess := e.signIn(t, name, temp)
	if sess.Restriction() != "password_change" {
		t.Fatalf("new user restriction = %q", sess.Restriction())
	}
	if err := e.svc.ChangePassword(ctx, sess, temp, password); err != nil {
		t.Fatal(err)
	}
	return u
}

func (e *env) signIn(t *testing.T, name, password string) *Session {
	t.Helper()
	res, err := e.svc.SignIn(ctx, SignInRequest{Username: name, Password: password, IP: "192.0.2.10", UserAgent: "test"})
	if err != nil {
		t.Fatalf("sign in %s: %v", name, err)
	}
	if res.Session == nil {
		t.Fatalf("sign in %s: got a challenge", name)
	}
	sess, err := e.svc.Authenticate(ctx, res.Session.Token)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

var bootPW = regexp.MustCompile(`First sign-in: username admin, one-time password ([A-Za-z0-9]{20}) `)

func TestBootstrapOnce(t *testing.T) {
	e := newEnv(t)
	created, err := e.svc.Bootstrap(ctx)
	if err != nil || !created {
		t.Fatalf("Bootstrap = %v, %v", created, err)
	}
	m := bootPW.FindStringSubmatch(e.log.String())
	if m == nil || !strings.Contains(e.log.String(), "level=WARN") {
		t.Fatalf("log = %s", e.log.String())
	}
	again, err := e.svc.Bootstrap(ctx)
	if err != nil || again {
		t.Fatalf("second Bootstrap = %v, %v", again, err)
	}
	if strings.Count(e.log.String(), "First sign-in") != 1 {
		t.Fatal("password printed twice")
	}
	if n, _ := e.svc.CountUsers(ctx); n != 1 || e.count(t, "user.create") != 1 {
		t.Fatalf("users = %d", n)
	}
	sess := e.signIn(t, "ADMIN", m[1])
	if sess.User.Role != RoleAdmin || sess.Restriction() != "password_change" {
		t.Fatalf("session = %+v", sess)
	}
	// The stored hash is not the password.
	var h string
	_ = e.db.Read().QueryRowContext(ctx, `SELECT password_hash FROM users`).Scan(&h)
	if strings.Contains(h, m[1]) {
		t.Fatal("password stored in clear")
	}
	// Until the password is changed, the admin can do nothing else, even through the service directly.
	name := "Acme"
	if _, err := e.svc.UpdateOrg(ctx, sess.Principal(""), OrgUpdate{Name: &name}); !errors.Is(err, ErrPasswordChangeRequired) {
		t.Fatalf("restricted admin: %v", err)
	}
	if _, err := e.svc.BeginTOTPSetup(ctx, sess); !errors.Is(err, ErrPasswordChangeRequired) {
		t.Fatalf("restricted 2FA setup: %v", err)
	}
	if err := e.svc.ChangePassword(ctx, sess, m[1], "short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak password: %v", err)
	}
	if err := e.svc.ChangePassword(ctx, sess, m[1], "a much better password"); err != nil {
		t.Fatal(err)
	}
	sess, err = e.svc.Authenticate(ctx, mustToken(t, e, "admin", "a much better password"))
	if err != nil || sess.Restriction() != "" {
		t.Fatalf("after change: %v %q", err, sess.Restriction())
	}
}

func mustToken(t *testing.T, e *env, name, pw string) string {
	t.Helper()
	res, err := e.svc.SignIn(ctx, SignInRequest{Username: name, Password: pw, IP: "192.0.2.10"})
	if err != nil || res.Session == nil {
		t.Fatalf("sign in: %v", err)
	}
	return res.Session.Token
}

func TestSignInLockoutPerUsername(t *testing.T) {
	e := newEnv(t)
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	for i := range 5 {
		_, err := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "wrong password", IP: "192.0.2.20"})
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	// Locked: even the right password is refused, with the lock end.
	_, err := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1", IP: "192.0.2.21"})
	var le *LockedError
	if !errors.As(err, &le) || !errors.Is(err, ErrLocked) || le.RetryAfter(e.clk.Now()) != 15*time.Minute {
		t.Fatalf("locked: %v", err)
	}
	if e.count(t, "auth.sign_in_failed") != 5 || e.count(t, "auth.lockout") != 1 {
		t.Fatalf("failed=%d lockout=%d", e.count(t, "auth.sign_in_failed"), e.count(t, "auth.lockout"))
	}
	e.clk.Advance(15 * time.Minute)
	if _, err := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1", IP: "192.0.2.21"}); err != nil {
		t.Fatalf("after lock: %v", err)
	}
}

func TestSignInLockoutPerIPAndUnknownUsers(t *testing.T) {
	e := newEnv(t)
	for i := range 8 {
		// A password typed into the username field must never reach the log.
		_, err := e.svc.SignIn(ctx, SignInRequest{Username: "hunter2-secret-" + string(rune('a'+i)), Password: "x", IP: "198.51.100.7"})
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	_, err := e.svc.SignIn(ctx, SignInRequest{Username: "someone", Password: "x", IP: "198.51.100.7"})
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("ip lock: %v", err)
	}
	var leak int
	_ = e.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM activity_log WHERE details LIKE '%hunter2%'`).Scan(&leak)
	var leak2 int
	_ = e.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM sign_in_throttle WHERE subject LIKE '%hunter2%'`).Scan(&leak2)
	if leak+leak2 != 0 {
		t.Fatal("typed username stored in clear")
	}
	// Another address is not affected.
	_, err = e.svc.SignIn(ctx, SignInRequest{Username: "someone", Password: "x", IP: "198.51.100.8"})
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("other ip: %v", err)
	}
}

func TestSessionTimeouts(t *testing.T) {
	e := newEnv(t)
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	tok := mustToken(t, e, "jdoe", "jdoe password 1")

	// Activity inside the idle window keeps the session alive (touch at most once a minute).
	for range 5 {
		e.clk.Advance(10 * time.Minute)
		if _, err := e.svc.Authenticate(ctx, tok); err != nil {
			t.Fatalf("active session: %v", err)
		}
	}
	// 50 minutes in; the absolute lifetime (1h) still ends it.
	e.clk.Advance(10 * time.Minute)
	if _, err := e.svc.Authenticate(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("absolute timeout: %v", err)
	}

	tok = mustToken(t, e, "jdoe", "jdoe password 1")
	e.clk.Advance(15 * time.Minute)
	if _, err := e.svc.Authenticate(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("idle timeout: %v", err)
	}
	n, err := e.svc.PruneExpired(ctx)
	if err != nil || n != 3 || e.count(t, "session.prune") != 1 { // the two above and the setup session
		t.Fatalf("prune = %d, %v", n, err)
	}
	if _, err := e.svc.Authenticate(ctx, "not-a-token"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatal(err)
	}
}

func TestSignOutAndDeactivateEndSessions(t *testing.T) {
	e := newEnv(t)
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	sess := e.signIn(t, "jdoe", "jdoe password 1")
	if err := e.svc.SignOut(ctx, sess); err != nil || e.count(t, "auth.sign_out") != 1 {
		t.Fatal(err)
	}
	tok := mustToken(t, e, "jdoe", "jdoe password 1")
	if _, err := e.svc.Deactivate(ctx, cli, sess.User.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Authenticate(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session of deactivated user: %v", err)
	}
	if _, err := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1"}); !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("deactivated sign-in: %v", err)
	}
	if _, err := e.svc.Reactivate(ctx, cli, sess.User.ID); err != nil {
		t.Fatal(err)
	}
	_ = mustToken(t, e, "jdoe", "jdoe password 1")
}

func TestTOTPSignInReplayAndRecovery(t *testing.T) {
	e := newEnv(t)
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	sess := e.signIn(t, "jdoe", "jdoe password 1")
	setup, err := e.svc.BeginTOTPSetup(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	if setup.Issuer != "Telltale" || !strings.HasPrefix(setup.URL, "otpauth://totp/Telltale:jdoe?") {
		t.Fatalf("setup = %+v", setup)
	}
	secret, err := b32.DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	// The stored secret is encrypted.
	var sealed []byte
	_ = e.db.Read().QueryRowContext(ctx, `SELECT secret_encrypted FROM user_totp`).Scan(&sealed)
	if bytes.Contains(sealed, secret) {
		t.Fatal("TOTP secret stored in clear")
	}
	if _, err := e.svc.ConfirmTOTPSetup(ctx, sess, "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("wrong confirm code: %v", err)
	}
	codes, err := e.svc.ConfirmTOTPSetup(ctx, sess, TOTPCode(secret, e.clk.Now()))
	if err != nil || len(codes) != RecoveryCodeCount {
		t.Fatalf("confirm: %d %v", len(codes), err)
	}

	// The confirm code's step is used: the same code cannot complete a sign-in.
	res, err := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1", IP: "192.0.2.30"})
	if err != nil || res.Session != nil || res.Challenge == "" {
		t.Fatalf("want challenge: %+v %v", res, err)
	}
	if _, err := e.svc.CompleteSignIn(ctx, res.Challenge, TOTPCode(secret, e.clk.Now()), "192.0.2.30", ""); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("replayed code: %v", err)
	}
	e.clk.Advance(TOTPPeriod)
	code := TOTPCode(secret, e.clk.Now())
	ns, err := e.svc.CompleteSignIn(ctx, res.Challenge, code, "192.0.2.30", "")
	if err != nil || ns.Token == "" {
		t.Fatalf("complete: %v", err)
	}
	// The challenge is single use, and so is the code.
	if _, err := e.svc.CompleteSignIn(ctx, res.Challenge, code, "192.0.2.30", ""); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("challenge reuse: %v", err)
	}
	res2, _ := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1", IP: "192.0.2.30"})
	if _, err := e.svc.CompleteSignIn(ctx, res2.Challenge, code, "192.0.2.30", ""); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("code reuse in a new challenge: %v", err)
	}
	// A recovery code works once, in any case and with or without the dash.
	rc := strings.ToUpper(strings.ReplaceAll(codes[3], "-", ""))
	if _, err := e.svc.CompleteSignIn(ctx, res2.Challenge, rc, "192.0.2.30", ""); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	res3, _ := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1", IP: "192.0.2.30"})
	if _, err := e.svc.CompleteSignIn(ctx, res3.Challenge, codes[3], "192.0.2.30", ""); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("recovery code reuse: %v", err)
	}
	if left, _ := e.svc.RecoveryCodesLeft(ctx, sess.User.ID); left != 9 {
		t.Fatalf("left = %d", left)
	}
	if e.count(t, "user.2fa_enable") != 1 || e.count(t, "auth.recovery_code_used") != 1 || e.count(t, "auth.2fa_failed") != 3 {
		t.Fatalf("activity: enable=%d recovery=%d failed=%d", e.count(t, "user.2fa_enable"), e.count(t, "auth.recovery_code_used"), e.count(t, "auth.2fa_failed"))
	}
	var methods string
	_ = e.db.Read().QueryRowContext(ctx, `SELECT group_concat(json_extract(details, '$.method'), ',') FROM activity_log WHERE action = 'auth.sign_in'`).Scan(&methods)
	if !strings.HasSuffix(methods, "totp,recovery_code") {
		t.Fatalf("sign-in methods = %s", methods)
	}

	// Challenge attempts are capped.
	res4, _ := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1", IP: "192.0.2.31"})
	for range maxChallengeAttempts {
		_, _ = e.svc.CompleteSignIn(ctx, res4.Challenge, "000000", "192.0.2.31", "")
	}
	if _, err := e.svc.CompleteSignIn(ctx, res4.Challenge, TOTPCode(secret, e.clk.Now().Add(TOTPPeriod)), "192.0.2.31", ""); !errors.Is(err, ErrChallengeInvalid) && !errors.Is(err, ErrLocked) {
		t.Fatalf("after max attempts: %v", err)
	}
}

func TestRequire2FARestrictsSession(t *testing.T) {
	e := newEnv(t, func(p *Policy) { p.Require2FA = true })
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	sess := e.signIn(t, "jdoe", "jdoe password 1")
	if sess.Restriction() != "2fa_setup" || !errors.Is(sess.RestrictionError(), ErrTwoFactorSetupRequired) {
		t.Fatalf("restriction = %q", sess.Restriction())
	}
	setup, err := e.svc.BeginTOTPSetup(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := b32.DecodeString(setup.Secret)
	if _, err := e.svc.ConfirmTOTPSetup(ctx, sess, TOTPCode(secret, e.clk.Now())); err != nil {
		t.Fatal(err)
	}
	if sess.Restriction() != "" {
		t.Fatal("still restricted")
	}
	if err := e.svc.DisableTOTP(ctx, sess); !errors.Is(err, ErrTwoFactorRequired) {
		t.Fatalf("disable while required: %v", err)
	}
}

func TestReauthWindow(t *testing.T) {
	e := newEnv(t)
	e.user(t, "boss", RoleAdmin, "boss password 1")
	member := e.user(t, "jdoe", RoleMember, "jdoe password 1")
	sess := e.signIn(t, "boss", "boss password 1")
	p := sess.Principal("")
	// Fresh sign-in counts as re-authentication.
	if _, err := e.svc.ChangeRole(ctx, p, member.ID, RoleAdmin); err != nil {
		t.Fatalf("fresh session: %v", err)
	}
	e.clk.Advance(ReauthWindow + time.Second) // still inside the 15-minute idle timeout
	if _, err := e.svc.ChangeRole(ctx, sess.Principal(""), member.ID, RoleMember); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("stale: %v", err)
	}
	if err := e.svc.Reauthenticate(ctx, sess, "wrong password!", "", "192.0.2.10"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong reauth: %v", err)
	}
	if err := e.svc.Reauthenticate(ctx, sess, "boss password 1", "", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ChangeRole(ctx, sess.Principal(""), member.ID, RoleMember); err != nil {
		t.Fatalf("after reauth: %v", err)
	}
	if e.count(t, "auth.reauth") != 1 || e.count(t, "auth.reauth_failed") != 1 || e.count(t, "user.role_change") != 2 {
		t.Fatal("activity missing")
	}
	// A member is never allowed.
	msess := e.signIn(t, "jdoe", "jdoe password 1")
	if _, err := e.svc.ChangeRole(ctx, msess.Principal(""), member.ID, RoleAdmin); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member: %v", err)
	}
}

func TestLastAdminProtected(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	admin, _ := e.svc.GetUserByUsername(ctx, "admin")
	if _, err := e.svc.ChangeRole(ctx, cli, admin.ID, RoleMember); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote last admin: %v", err)
	}
	if _, err := e.svc.Deactivate(ctx, cli, admin.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("deactivate last admin: %v", err)
	}
}

func TestResetPasswordOffline(t *testing.T) {
	e := newEnv(t)
	e.user(t, "admin", RoleAdmin, "admin password 1")
	tok := mustToken(t, e, "admin", "admin password 1")
	temp, err := e.svc.ResetPasswordOffline(ctx, "")
	if err != nil || len(temp) != TempPasswordLength {
		t.Fatalf("reset: %v", err)
	}
	if _, err := e.svc.Authenticate(ctx, tok); !errors.Is(err, ErrSessionInvalid) {
		t.Fatal("old session survived the reset")
	}
	if _, err := e.svc.SignIn(ctx, SignInRequest{Username: "admin", Password: "admin password 1"}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("old password still works")
	}
	sess := e.signIn(t, "admin", temp)
	if sess.Restriction() != "password_change" {
		t.Fatal("reset does not force a change")
	}
	var actorType, actorName string
	var via *string
	_ = e.db.Read().QueryRowContext(ctx, `SELECT actor_type, actor_name, via FROM activity_log WHERE action = 'user.password_reset'`).Scan(&actorType, &actorName, &via)
	if actorType != "system" || actorName != "cli" || via != nil {
		t.Fatalf("actor = %s %s %v", actorType, actorName, via)
	}
	if _, err := e.svc.ResetPasswordOffline(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestActivityInSameTransaction(t *testing.T) {
	e := newEnv(t)
	u, _, err := e.svc.CreateUser(ctx, cli, NewUser{Username: "jdoe", Email: "JDoe@Example.com", Role: RoleMember})
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "jdoe@example.com" {
		t.Fatalf("email = %q", u.Email)
	}
	// The activity row carries the same timestamp as the row it describes: one transaction, one clock read.
	var userAt, actAt int64
	_ = e.db.Read().QueryRowContext(ctx, `SELECT created_at FROM users WHERE id = ?`, u.ID).Scan(&userAt)
	_ = e.db.Read().QueryRowContext(ctx, `SELECT created_at FROM activity_log WHERE action = 'user.create' AND target_id = ?`, u.ID).Scan(&actAt)
	if userAt == 0 || userAt != actAt {
		t.Fatalf("user %d activity %d", userAt, actAt)
	}
	// A rejected change writes neither the row nor the entry.
	if _, _, err := e.svc.CreateUser(ctx, cli, NewUser{Username: "JDOE", Role: RoleMember}); !errors.Is(err, ErrUsernameTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, _, err := e.svc.CreateUser(ctx, cli, NewUser{Username: "other", Email: "jdoe@example.com", Role: RoleMember}); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate email: %v", err)
	}
	if e.count(t, "user.create") != 1 {
		t.Fatal("activity written for a rejected change")
	}
	// An actor that activity_log would refuse rolls the whole change back.
	bad := Principal{UserID: 9, Username: "x", Role: RoleAdmin, Via: "telnet", ReauthUntil: e.clk.Now().Add(time.Minute)}
	if _, err := e.svc.ChangeRole(ctx, bad, u.ID, RoleAdmin); err == nil {
		t.Fatal("invalid actor accepted")
	}
	if got, _ := e.svc.GetUser(ctx, u.ID); got.Role != RoleMember {
		t.Fatal("change committed without its activity entry")
	}
	// Agents and users act as themselves (D18).
	p := Principal{UserID: u.ID, Username: "jdoe", Role: RoleMember, Via: activity.ViaAPI}
	if p.Actor().Type != activity.ActorUser || SystemPrincipal("cli").Actor().Type != activity.ActorSystem {
		t.Fatal("actor types")
	}
}

func TestOrgSettings(t *testing.T) {
	e := newEnv(t, func(p *Policy) { p.Require2FA = true })
	o, err := e.svc.GetOrg(ctx)
	if err != nil || o.Slug != "default" || o.URL != "https://telltale.example.com" || !o.Require2FAByConfig {
		t.Fatalf("org = %+v %v", o, err)
	}
	name, slug, tz, ret, act := "Acme", "acme", "Europe/Berlin", 30, 0
	o, err = e.svc.UpdateOrg(ctx, cli, OrgUpdate{Name: &name, Slug: &slug, Timezone: &tz, EventRetentionDays: &ret, ActivityRetentionDays: &act})
	if err != nil {
		t.Fatal(err)
	}
	if o.Name != "Acme" || o.Slug != "acme" || len(o.SlugAliases) != 1 || o.SlugAliases[0] != "default" || o.EventRetentionDays != 30 {
		t.Fatalf("org = %+v", o)
	}
	slug2 := "acme-inc"
	if _, err := e.svc.UpdateOrg(ctx, cli, OrgUpdate{Slug: &slug2}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"acme-inc", "acme", "default"} {
		if ok, _ := e.svc.ResolveOrgSlug(ctx, s); !ok {
			t.Errorf("slug %s not resolved", s)
		}
	}
	// Going back to an old slug removes it from the aliases.
	if o, _ = e.svc.UpdateOrg(ctx, cli, OrgUpdate{Slug: &slug}); len(o.SlugAliases) != 2 || o.SlugAliases[1] != "acme-inc" {
		t.Fatalf("aliases = %v", o.SlugAliases)
	}
	badTZ := "Mars/Olympus"
	if _, err := e.svc.UpdateOrg(ctx, cli, OrgUpdate{Timezone: &badTZ}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad tz: %v", err)
	}
	if e.count(t, "org.update") != 3 {
		t.Fatalf("org.update = %d", e.count(t, "org.update"))
	}
	var details string
	_ = e.db.Read().QueryRowContext(ctx, `SELECT details FROM activity_log WHERE action = 'org.update' ORDER BY id LIMIT 1`).Scan(&details)
	if !strings.Contains(details, `"slug":{"from":"default","to":"acme"}`) {
		t.Fatalf("details = %s", details)
	}
}

func TestBranding(t *testing.T) {
	e := newEnv(t)
	app, text := "Acme Errors", "Sign in with your Acme account."
	b, checks, err := e.svc.UpdateBranding(ctx, cli, BrandingUpdate{AppName: &app, SignInText: &text,
		Colours: &Colours{PrimaryLight: "#2563EB", PrimaryDark: "#60a5fa"}})
	if err != nil || b.AppName != app || b.Colours.PrimaryLight != "#2563eb" || len(checks) != 2 {
		t.Fatalf("branding = %+v %v %v", b, checks, err)
	}
	if _, _, err := e.svc.UpdateBranding(ctx, cli, BrandingUpdate{Colours: &Colours{PrimaryLight: "#fde047"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("low contrast accepted: %v", err)
	}
	// The other settings keys survive a branding change.
	if err := e.db.Write(ctx, func(ctx context.Context, tx bunTx) error {
		_, err := tx.ExecContext(ctx, `UPDATE organisation SET settings = json_set(settings, '$.other', 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	empty := ""
	if _, _, err := e.svc.UpdateBranding(ctx, cli, BrandingUpdate{SignInText: &empty}); err != nil {
		t.Fatal(err)
	}
	var other int
	_ = e.db.Read().QueryRowContext(ctx, `SELECT json_extract(settings, '$.other') FROM organisation`).Scan(&other)
	if other != 1 {
		t.Fatal("unrelated settings lost")
	}

	// TOTP issuer follows the app name.
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	sess := e.signIn(t, "jdoe", "jdoe password 1")
	if setup, err := e.svc.BeginTOTPSetup(ctx, sess); err != nil || setup.Issuer != app {
		t.Fatalf("issuer = %q %v", setup.Issuer, err)
	}

	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="x()"><script>x()</script><circle r="4"/></svg>`)
	a, err := e.svc.SetAsset(ctx, cli, AssetLogoLight, svg)
	if err != nil || a.ContentType != TypeSVG {
		t.Fatal(err)
	}
	got, err := e.svc.GetAsset(ctx, AssetLogoLight)
	if err != nil || bytes.Contains(got.Bytes, []byte("script")) || bytes.Contains(got.Bytes, []byte("onload")) || got.SHA256 != a.SHA256 {
		t.Fatalf("stored = %s %v", got.Bytes, err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 100)...)
	if a, err := e.svc.SetAsset(ctx, cli, AssetLogoLight, png); err != nil || a.ContentType != TypePNG {
		t.Fatalf("png replace: %v", err)
	}
	ico := []byte{0, 0, 1, 0, 1, 0, 16, 16}
	if _, err := e.svc.SetAsset(ctx, cli, AssetLogoDark, ico); !errors.Is(err, ErrBadImage) {
		t.Fatalf("ico logo: %v", err)
	}
	if a, err := e.svc.SetAsset(ctx, cli, AssetFavicon, ico); err != nil || a.ContentType != TypeICO {
		t.Fatalf("ico favicon: %v", err)
	}
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, MaxAssetBytes)...)
	if _, err := e.svc.SetAsset(ctx, cli, AssetFavicon, big); !errors.Is(err, ErrBadImage) {
		t.Fatalf("too big: %v", err)
	}
	if _, err := e.svc.SetAsset(ctx, cli, AssetFavicon, []byte("GIF89a")); !errors.Is(err, ErrBadImage) {
		t.Fatalf("gif: %v", err)
	}
	b, _ = e.svc.GetBranding(ctx)
	if len(b.Assets) != 2 {
		t.Fatalf("assets = %+v", b.Assets)
	}
	if err := e.svc.DeleteAsset(ctx, cli, AssetFavicon); err != nil {
		t.Fatal(err)
	}
	if e.count(t, "branding.update") != 2 || e.count(t, "branding.asset_set") != 3 || e.count(t, "branding.asset_delete") != 1 {
		t.Fatal("branding activity")
	}
	// Branding needs an admin.
	if _, _, err := e.svc.UpdateBranding(ctx, sess.Principal(""), BrandingUpdate{AppName: &app}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member branding: %v", err)
	}
}

func TestResetTOTPByAdmin(t *testing.T) {
	e := newEnv(t)
	e.user(t, "jdoe", RoleMember, "jdoe password 1")
	sess := e.signIn(t, "jdoe", "jdoe password 1")
	setup, _ := e.svc.BeginTOTPSetup(ctx, sess)
	secret, _ := b32.DecodeString(setup.Secret)
	if _, err := e.svc.ConfirmTOTPSetup(ctx, sess, TOTPCode(secret, e.clk.Now())); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ResetTOTP(ctx, cli, sess.User.ID); err != nil {
		t.Fatal(err)
	}
	// Signed out, and the next sign-in is password only.
	if _, err := e.svc.Authenticate(ctx, sessToken(t, e, sess)); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("session after 2FA reset: %v", err)
	}
	res, err := e.svc.SignIn(ctx, SignInRequest{Username: "jdoe", Password: "jdoe password 1"})
	if err != nil || res.Session == nil {
		t.Fatalf("password-only sign-in after reset: %+v %v", res, err)
	}
	if e.count(t, "user.2fa_reset") != 1 {
		t.Fatal("activity")
	}
}

// sessToken cannot recover a cookie from a Session (only the hash is kept), so it checks the row directly.
func sessToken(t *testing.T, e *env, sess *Session) string {
	t.Helper()
	var n int
	_ = e.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id_hash = ?`, sess.idHash).Scan(&n)
	if n != 0 {
		t.Fatal("session row survived")
	}
	return "gone"
}
