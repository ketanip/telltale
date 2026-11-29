package identity

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Sign-in second step limits.
const (
	ChallengeLifetime    = 5 * time.Minute
	maxChallengeAttempts = 5
)

// SignInRequest is one sign-in attempt. IP is the client address (ClientIP); UserAgent is stored on the
// session for the session list.
type SignInRequest struct {
	Username  string
	Password  string
	IP        string
	UserAgent string
}

// SignInResult is the outcome of a correct password: either a session (no TOTP), or a challenge token for
// the second step (CompleteSignIn), valid ChallengeLifetime.
type SignInResult struct {
	Session          *NewSession
	Challenge        string
	ChallengeExpires time.Time
}

type signInUser struct {
	User
	hash string
}

func (s *Service) loadSignInUser(ctx context.Context, username string) (*signInUser, error) {
	row := s.db.Read().QueryRowContext(ctx, `SELECT u.password_hash, `+userCols+` FROM users u WHERE u.username = ?`, username)
	var h string
	u, err := scanUser(prefixRow{row: row, pre: []any{&h}})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &signInUser{User: u, hash: h}, nil
}

// prefixRow scans the first columns into pre, then hands the rest to the wrapped scan (scanUser).
type prefixRow struct {
	row interface{ Scan(...any) error }
	pre []any
}

func (p prefixRow) Scan(dest ...any) error { return p.row.Scan(append(p.pre, dest...)...) }

// SignIn checks username and password. Errors: *LockedError (ErrLocked), ErrInvalidCredentials (also for an
// unknown username, after the same Argon2 work), ErrUserDisabled (correct password, deactivated account).
// Every failure and success writes an activity entry.
func (s *Service) SignIn(ctx context.Context, req SignInRequest) (SignInResult, error) {
	username := normaliseUsername(req.Username)
	if err := s.checkLock(ctx, username, req.IP); err != nil {
		return SignInResult{}, err
	}
	u, err := s.loadSignInUser(ctx, username)
	if err != nil {
		return SignInResult{}, err
	}
	hash := s.dummyHash()
	if u != nil {
		hash = u.hash
	}
	// Argon2 runs outside the write transaction: the single writer is never held for a hash.
	ok, err := VerifyPassword(hash, req.Password)
	if err != nil {
		return SignInResult{}, err
	}
	if u == nil || !ok {
		f := failure{username: username, ip: req.IP, action: "auth.sign_in_failed", reason: "wrong username or password"}
		if u != nil {
			f.user = &u.User
		}
		return SignInResult{}, s.failure(ctx, f, ErrInvalidCredentials)
	}
	if !u.Active() {
		return SignInResult{}, s.failure(ctx, failure{user: &u.User, username: username, ip: req.IP,
			action: "auth.sign_in_failed", reason: "account deactivated"}, ErrUserDisabled)
	}
	var res SignInResult
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		if u.TOTPEnabled {
			token, h := newToken()
			exp := now.Add(ChallengeLifetime)
			if _, err := tx.ExecContext(ctx, `DELETE FROM sign_in_challenges WHERE user_id = ?`, u.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sign_in_challenges (id_hash, user_id, created_at, expires_at)
				VALUES (?, ?, ?, ?)`, h, u.ID, ms(now), ms(exp)); err != nil {
				return err
			}
			res = SignInResult{Challenge: token, ChallengeExpires: exp}
			return nil // the sign-in is logged when the second step completes
		}
		ns, err := s.completeSignIn(ctx, tx, &u.User, "password", req.IP, req.UserAgent, now)
		res.Session = &ns
		return err
	})
	return res, err
}

func (s *Service) completeSignIn(ctx context.Context, tx bun.Tx, u *User, method, ip, ua string, now time.Time) (NewSession, error) {
	ns, err := s.createSession(ctx, tx, u.ID, ip, ua, now)
	if err != nil {
		return NewSession{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET last_sign_in_at = ? WHERE id = ?`, ms(now), u.ID); err != nil {
		return NewSession{}, err
	}
	if err := clearUserThrottle(ctx, tx, u.Username); err != nil {
		return NewSession{}, err
	}
	err = activity.Record(ctx, tx, now, activity.UserActor(u.ID, u.Username, activity.ViaUI), activity.Entry{
		Action: "auth.sign_in", TargetType: "user", TargetID: u.ID,
		Details: map[string]any{"method": method, "ip": ip},
	})
	return ns, err
}

// CompleteSignIn finishes a sign-in with the challenge from SignIn and a TOTP code or a recovery code.
// Errors: ErrChallengeInvalid (expired, used, too many attempts), *LockedError, ErrInvalidCode.
func (s *Service) CompleteSignIn(ctx context.Context, challenge, code, ip, ua string) (NewSession, error) {
	if challenge == "" || len(challenge) > 128 {
		return NewSession{}, ErrChallengeInvalid
	}
	h := hashToken(challenge)
	var userID int64
	var exp int64
	var attempts int
	err := s.db.Read().QueryRowContext(ctx, `SELECT user_id, expires_at, attempts FROM sign_in_challenges WHERE id_hash = ?`, h).
		Scan(&userID, &exp, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return NewSession{}, ErrChallengeInvalid
	}
	if err != nil {
		return NewSession{}, err
	}
	if !s.now().Before(fromMs(exp)) || attempts >= maxChallengeAttempts {
		return NewSession{}, ErrChallengeInvalid
	}
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return NewSession{}, err
	}
	if !u.Active() {
		return NewSession{}, ErrChallengeInvalid
	}
	if err := s.checkLock(ctx, u.Username, ip); err != nil {
		return NewSession{}, err
	}
	var ns NewSession
	var verified bool
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		method, ok, err := s.verifySecondFactor(ctx, tx, &u, code, now)
		if err != nil || !ok {
			return err
		}
		verified = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM sign_in_challenges WHERE id_hash = ?`, h); err != nil {
			return err
		}
		ns, err = s.completeSignIn(ctx, tx, &u, method, ip, ua, now)
		return err
	})
	if err != nil {
		return NewSession{}, err
	}
	if !verified {
		return NewSession{}, s.failure(ctx, failure{user: &u, username: u.Username, ip: ip, action: "auth.2fa_failed",
			reason: "wrong or reused code", extra: func(ctx context.Context, tx bun.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE sign_in_challenges SET attempts = attempts + 1 WHERE id_hash = ?`, h)
				return err
			}}, ErrInvalidCode)
	}
	return ns, nil
}

// verifySecondFactor checks code as a TOTP code (refusing replays: the step must be above last_used_step) or,
// if it has the recovery-code shape, as an unused recovery code, and consumes it in tx. ok is false for a
// wrong or reused code; err is ErrTOTPNotEnabled when the user has no confirmed TOTP.
func (s *Service) verifySecondFactor(ctx context.Context, tx bun.Tx, u *User, code string, now time.Time) (method string, ok bool, err error) {
	secret, lastStep, confirmed, err := s.loadTOTP(ctx, tx, u.ID)
	if err != nil {
		return "", false, err
	}
	if !confirmed {
		return "", false, ErrTOTPNotEnabled
	}
	if looksLikeRecoveryCode(code) {
		res, err := tx.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`,
			ms(now), u.ID, s.keys.recoveryHash(u.ID, code))
		if err != nil {
			return "", false, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return "", false, nil
		}
		var left int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, u.ID).Scan(&left); err != nil {
			return "", false, err
		}
		if err := activity.Record(ctx, tx, now, activity.UserActor(u.ID, u.Username, activity.ViaUI), activity.Entry{
			Action: "auth.recovery_code_used", TargetType: "user", TargetID: u.ID,
			Details: map[string]any{"remaining": left},
		}); err != nil {
			return "", false, err
		}
		return "recovery_code", true, nil
	}
	step, good := verifyTOTP(secret, code, now, lastStep)
	if !good {
		return "", false, nil
	}
	// Conditional update: two requests racing with the same code cannot both succeed.
	res, err := tx.ExecContext(ctx, `UPDATE user_totp SET last_used_step = ? WHERE user_id = ? AND last_used_step < ?`, step, u.ID, step)
	if err != nil {
		return "", false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", false, nil
	}
	return "totp", true, nil
}

func (s *Service) loadTOTP(ctx context.Context, q bun.IDB, userID int64) (secret []byte, lastStep int64, confirmed bool, err error) {
	var sealed []byte
	var conf sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT secret_encrypted, last_used_step, confirmed_at FROM user_totp WHERE user_id = ?`, userID).
		Scan(&sealed, &lastStep, &conf)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	secret, err = s.keys.open(sealed, userAAD(userID))
	return secret, lastStep, conf.Valid, err
}

func userAAD(id int64) []byte { return []byte("user:" + strconv.FormatInt(id, 10)) }

// Reauthenticate marks sess re-authenticated for ReauthWindow after the password and, when the user has TOTP,
// a code (D24 "sudo" for tokens, roles, org settings, branding, restore). Failures count towards the lockout.
// On success sess.ReauthAt is updated in place.
func (s *Service) Reauthenticate(ctx context.Context, sess *Session, password, code, ip string) error {
	if sess == nil {
		return ErrSessionInvalid
	}
	u := sess.User
	if err := s.checkLock(ctx, u.Username, ip); err != nil {
		return err
	}
	hash, err := s.passwordHash(ctx, u.ID)
	if err != nil {
		return err
	}
	ok, err := VerifyPassword(hash, password)
	if err != nil {
		return err
	}
	if !ok {
		return s.failure(ctx, failure{user: &u, username: u.Username, ip: ip, action: "auth.reauth_failed", reason: "wrong password"}, ErrInvalidCredentials)
	}
	var verified bool
	var now time.Time
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now = s.now()
		method := "password"
		if u.TOTPEnabled {
			m, ok, err := s.verifySecondFactor(ctx, tx, &u, code, now)
			if err != nil || !ok {
				return err
			}
			method += "+" + m
		}
		verified = true
		res, err := tx.ExecContext(ctx, `UPDATE sessions SET reauth_at = ? WHERE id_hash = ?`, ms(now), sess.idHash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrSessionInvalid
		}
		return activity.Record(ctx, tx, now, sess.Principal("").Actor(), activity.Entry{
			Action: "auth.reauth", TargetType: "user", TargetID: u.ID, Details: map[string]any{"method": method},
		})
	})
	if err != nil {
		return err
	}
	if !verified {
		return s.failure(ctx, failure{user: &u, username: u.Username, ip: ip, action: "auth.reauth_failed", reason: "wrong or reused code"}, ErrInvalidCode)
	}
	sess.ReauthAt = &now
	return nil
}
