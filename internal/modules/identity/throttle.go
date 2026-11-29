package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Throttling and temporary lockout (D24). Failures are counted per username and per client IP in a window of
// auth.lockout_duration; reaching auth.max_failed_sign_ins (username) or auth.max_failed_sign_ins_per_ip (IP)
// locks that subject for auth.lockout_duration. While locked, attempts are refused without checking the
// password (so a lock also stops guessing) and without writing anything (so a flood cannot grow the log).

const (
	scopeUser = "user"
	scopeIP   = "ip"
)

// userSubject keys the username scope by a hash: what someone typed into the username field (sometimes a
// password) is never stored in clear.
func userSubject(username string) string {
	h := sha256.Sum256([]byte("user:" + normaliseUsername(username)))
	return hex.EncodeToString(h[:16])
}

func ipSubject(ip string) string {
	if ip == "" {
		return "unknown"
	}
	return clip(ip, 64)
}

// checkLock returns a *LockedError when username or ip is locked now.
func (s *Service) checkLock(ctx context.Context, username, ip string) error {
	now := s.now()
	var until int64
	for _, k := range [][2]string{{scopeUser, userSubject(username)}, {scopeIP, ipSubject(ip)}} {
		var lu sql.NullInt64
		err := s.db.Read().QueryRowContext(ctx, `SELECT locked_until FROM sign_in_throttle WHERE scope = ? AND subject = ?`,
			k[0], k[1]).Scan(&lu)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if lu.Valid && lu.Int64 > ms(now) && lu.Int64 > until {
			until = lu.Int64
		}
	}
	if until > 0 {
		return &LockedError{Until: fromMs(until)}
	}
	return nil
}

// addFailure counts one failure for (scope, subject) in tx and returns the lock end when this failure locked it.
func (s *Service) addFailure(ctx context.Context, tx bun.Tx, scope, subject string, limit int, now time.Time) (*time.Time, error) {
	var failures int
	var start int64
	err := tx.QueryRowContext(ctx, `SELECT failures, window_start FROM sign_in_throttle WHERE scope = ? AND subject = ?`,
		scope, subject).Scan(&failures, &start)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && fromMs(start).Add(s.policy.LockoutDuration).Compare(now) <= 0:
		failures, start = 0, ms(now) // no row, or the window (and any lock) is over: start again
	case err != nil:
		return nil, err
	}
	failures++
	var locked any
	var until *time.Time
	if failures >= limit {
		u := now.Add(s.policy.LockoutDuration)
		until, locked = &u, ms(u)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sign_in_throttle (scope, subject, failures, window_start, locked_until, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (scope, subject) DO UPDATE SET failures = excluded.failures, window_start = excluded.window_start,
			locked_until = excluded.locked_until, updated_at = excluded.updated_at`,
		scope, subject, failures, start, locked, ms(now))
	if failures > limit {
		until = nil // already reported when the lock started
	}
	return until, err
}

func clearUserThrottle(ctx context.Context, tx bun.Tx, username string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM sign_in_throttle WHERE scope = 'user' AND subject = ?`, userSubject(username))
	return err
}

// failure describes a failed authentication step.
type failure struct {
	user     *User  // nil when the username does not exist
	username string // as typed (only hashed into the throttle; logged only when it names a real user)
	ip       string
	action   string // auth.sign_in_failed, auth.2fa_failed, auth.reauth_failed, user.password_change_failed
	reason   string
	extra    func(ctx context.Context, tx bun.Tx) error // more writes in the same transaction (challenge attempts)
}

// failure records f (throttle counters, activity entries, lockout entries) in one transaction and returns ret.
func (s *Service) failure(ctx context.Context, f failure, ret error) error {
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		if f.extra != nil {
			if err := f.extra(ctx, tx); err != nil {
				return err
			}
		}
		userLock, err := s.addFailure(ctx, tx, scopeUser, userSubject(f.username), s.policy.MaxFailedSignIns, now)
		if err != nil {
			return err
		}
		ipLock, err := s.addFailure(ctx, tx, scopeIP, ipSubject(f.ip), s.policy.MaxFailedSignInsPerIP, now)
		if err != nil {
			return err
		}
		// Nobody is authenticated: the actor is the system's sign-in guard; the user is the target.
		actor := activity.SystemActor("sign-in")
		details := map[string]any{"reason": f.reason, "ip": f.ip}
		var target int64
		if f.user != nil {
			target = f.user.ID
			details["username"] = f.user.Username
		} else {
			details["username_known"] = false
		}
		if err := activity.Record(ctx, tx, now, actor, activity.Entry{Action: f.action, TargetType: "user", TargetID: target, Details: details}); err != nil {
			return err
		}
		for _, l := range []struct {
			scope string
			until *time.Time
		}{{scopeUser, userLock}, {scopeIP, ipLock}} {
			if l.until == nil {
				continue
			}
			d := map[string]any{"scope": l.scope, "ip": f.ip, "until": l.until.UnixMilli()}
			if f.user != nil {
				d["username"] = f.user.Username
			}
			if err := activity.Record(ctx, tx, now, actor, activity.Entry{Action: "auth.lockout", TargetType: "user", TargetID: target, Details: d}); err != nil {
				return err
			}
			s.log.Warn("sign-in lockout", "scope", l.scope, "ip", f.ip, "until", l.until)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return ret
}
