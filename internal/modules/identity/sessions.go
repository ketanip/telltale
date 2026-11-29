package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// touchInterval: last_seen_at is written at most this often per session (schema spec section 9).
const touchInterval = time.Minute

// Session is a validated server-side session with its user.
type Session struct {
	ID         string // hex SHA-256 of the cookie token: safe to show and to revoke by, useless as a cookie
	User       User
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time  // absolute end
	ReauthAt   *time.Time // last re-authentication
	IP         string
	UserAgent  string
	// Via is where the session is used from; activity.ViaUI unless the caller sets it.
	Via string
	// Needs2FASetup: two-factor is required (auth.require_2fa or the organisation setting) and the user has
	// not set it up. Like MustChangePassword, the session may then only reach the screens that fix it.
	Needs2FASetup bool

	idHash []byte
}

// Restriction names what the user must do before using anything else: "password_change", "2fa_setup" or "".
func (s *Session) Restriction() string {
	switch {
	case s.User.MustChangePassword:
		return "password_change"
	case s.Needs2FASetup:
		return "2fa_setup"
	}
	return ""
}

// RestrictionError is the error for Restriction, nil when there is none.
func (s *Session) RestrictionError() error {
	switch s.Restriction() {
	case "password_change":
		return ErrPasswordChangeRequired
	case "2fa_setup":
		return ErrTwoFactorSetupRequired
	}
	return nil
}

// ReauthUntil is when the current re-authentication ends (zero when there is none).
func (s *Session) ReauthUntil() time.Time {
	if s.ReauthAt == nil {
		return time.Time{}
	}
	return s.ReauthAt.Add(ReauthWindow)
}

// Principal is the acting user of this session, through via ("" = s.Via, else ui).
func (s *Session) Principal(via string) Principal {
	if via == "" {
		via = s.Via
	}
	if via == "" {
		via = activity.ViaUI
	}
	return Principal{UserID: s.User.ID, Username: s.User.Username, Role: s.User.Role, Via: via,
		ReauthUntil: s.ReauthUntil(), Restricted: s.RestrictionError()}
}

// NewSession is a freshly created session: Token goes into the cookie (Cookie.Set) and is never stored.
type NewSession struct {
	Token     string
	ExpiresAt time.Time
}

func newToken() (string, []byte) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	t := base64.RawURLEncoding.EncodeToString(b)
	return t, hashToken(t)
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func (s *Service) createSession(ctx context.Context, tx bun.Tx, userID int64, ip, ua string, now time.Time) (NewSession, error) {
	token, h := newToken()
	exp := now.Add(s.policy.SessionLifetime)
	// A sign-in is a full authentication, so it opens the re-authentication window too.
	_, err := tx.ExecContext(ctx, `INSERT INTO sessions (id_hash, user_id, created_at, last_seen_at, expires_at, reauth_at, ip, user_agent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, h, userID, ms(now), ms(now), ms(exp), ms(now), nullStr(clip(ip, 45)), nullStr(clip(ua, 512)))
	return NewSession{Token: token, ExpiresAt: exp}, err
}

const sessionQuery = `SELECT s.id_hash, s.created_at, s.last_seen_at, s.expires_at, s.reauth_at, s.ip, s.user_agent,
	(SELECT require_2fa FROM organisation WHERE id = 1), ` + userCols + `
	FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id_hash = ?`

func (s *Service) loadSession(ctx context.Context, q bun.IDB, h []byte) (*Session, error) {
	var sess Session
	var created, last, exp int64
	var reauth sql.NullInt64
	var ip, ua sql.NullString
	var orgReq sql.NullInt64
	row := q.QueryRowContext(ctx, sessionQuery, h)
	u, err := scanUser(prefixRow{row: row, pre: []any{&sess.idHash, &created, &last, &exp, &reauth, &ip, &ua, &orgReq}})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, err
	}
	sess.User = u
	sess.ID = hex.EncodeToString(sess.idHash)
	sess.CreatedAt, sess.LastSeenAt, sess.ExpiresAt = fromMs(created), fromMs(last), fromMs(exp)
	if reauth.Valid {
		sess.ReauthAt = optTime(&reauth.Int64)
	}
	sess.IP, sess.UserAgent = ip.String, ua.String
	sess.Needs2FASetup = (s.policy.Require2FA || orgReq.Int64 == 1) && !u.TOTPEnabled
	return &sess, nil
}

// Authenticate validates a session cookie token: the session must exist, be inside its absolute lifetime and
// idle timeout, and belong to an active user. It refreshes last_seen_at at most once a minute. The returned
// session may carry a Restriction the caller must honour (RequireUnrestricted).
func (s *Service) Authenticate(ctx context.Context, token string) (*Session, error) {
	if token == "" || len(token) > 128 {
		return nil, ErrSessionInvalid
	}
	h := hashToken(token)
	sess, err := s.loadSession(ctx, s.db.Read(), h)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if !now.Before(sess.ExpiresAt) || now.Sub(sess.LastSeenAt) >= s.policy.IdleTimeout || !sess.User.Active() {
		return nil, ErrSessionInvalid // removed by PruneExpired (or already by Deactivate)
	}
	if now.Sub(sess.LastSeenAt) >= touchInterval {
		// Bookkeeping, not a state change people act on: no activity entry (like token last_used_at).
		err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id_hash = ?`, ms(now), h)
			return err
		})
		if err != nil {
			s.log.Warn("session touch failed", "err", err)
		} else {
			sess.LastSeenAt = now
		}
	}
	return sess, nil
}

// SignOut ends sess.
func (s *Service) SignOut(ctx context.Context, sess *Session) error {
	if sess == nil {
		return ErrSessionInvalid
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ?`, sess.idHash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		return activity.Record(ctx, tx, s.now(), sess.Principal("").Actor(), activity.Entry{
			Action: "auth.sign_out", TargetType: "user", TargetID: sess.User.ID,
		})
	})
}

// SessionInfo is a row of a user's session list.
type SessionInfo struct {
	ID         string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	IP         string
	UserAgent  string
}

// ListSessions lists userID's live sessions, newest first: the user themself or an admin.
func (s *Service) ListSessions(ctx context.Context, p Principal, userID int64) ([]SessionInfo, error) {
	if !p.IsSystem() && p.UserID != userID && !p.IsAdmin() {
		return nil, ErrForbidden
	}
	now := s.now()
	rows, err := s.db.Read().QueryContext(ctx, `SELECT id_hash, created_at, last_seen_at, expires_at, ip, user_agent
		FROM sessions WHERE user_id = ? AND expires_at > ? AND last_seen_at > ? ORDER BY created_at DESC`,
		userID, ms(now), ms(now.Add(-s.policy.IdleTimeout)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var h []byte
		var c, l, e int64
		var ip, ua sql.NullString
		if err := rows.Scan(&h, &c, &l, &e, &ip, &ua); err != nil {
			return nil, err
		}
		out = append(out, SessionInfo{ID: hex.EncodeToString(h), CreatedAt: fromMs(c), LastSeenAt: fromMs(l),
			ExpiresAt: fromMs(e), IP: ip.String, UserAgent: ua.String})
	}
	return out, rows.Err()
}

// RevokeSession ends one session (by SessionInfo.ID) of userID: the user themself or an admin.
func (s *Service) RevokeSession(ctx context.Context, p Principal, userID int64, sessionID string) error {
	if !p.IsSystem() && p.UserID != userID && !p.IsAdmin() {
		return ErrForbidden
	}
	h, err := hex.DecodeString(sessionID)
	if err != nil || len(h) != 32 {
		return ErrNotFound
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id_hash = ? AND user_id = ?`, h, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return activity.Record(ctx, tx, s.now(), p.Actor(), activity.Entry{
			Action: "session.revoke", TargetType: "user", TargetID: userID,
			Details: map[string]any{"session": sessionID[:12]},
		})
	})
}

// RevokeAllSessions ends every session of userID: the user themself or an admin.
func (s *Service) RevokeAllSessions(ctx context.Context, p Principal, userID int64) (int64, error) {
	if !p.IsSystem() && p.UserID != userID && !p.IsAdmin() {
		return 0, ErrForbidden
	}
	var n int64
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var err error
		if n, err = deleteSessions(ctx, tx, userID); err != nil || n == 0 {
			return err
		}
		return activity.Record(ctx, tx, s.now(), p.Actor(), activity.Entry{
			Action: "session.revoke_all", TargetType: "user", TargetID: userID,
			Details: map[string]any{"sessions_revoked": n},
		})
	})
	return n, err
}

// PruneExpired deletes sessions past their lifetime or idle timeout, expired sign-in challenges and stale
// throttle rows. Run it periodically (e.g. every 10 minutes). One activity entry per run that deleted any
// session.
func (s *Service) PruneExpired(ctx context.Context) (sessions int64, err error) {
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?`,
			ms(now), ms(now.Add(-s.policy.IdleTimeout)))
		if err != nil {
			return err
		}
		sessions, _ = res.RowsAffected()
		if _, err := tx.ExecContext(ctx, `DELETE FROM sign_in_challenges WHERE expires_at <= ?`, ms(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sign_in_throttle WHERE updated_at <= ? AND (locked_until IS NULL OR locked_until <= ?)`,
			ms(now.Add(-s.policy.LockoutDuration)), ms(now)); err != nil {
			return err
		}
		if sessions == 0 {
			return nil
		}
		return activity.Record(ctx, tx, now, activity.SystemActor("session-cleanup"), activity.Entry{
			Action: "session.prune", TargetType: "session", Details: map[string]any{"sessions_removed": sessions},
		})
	})
	return sessions, err
}
