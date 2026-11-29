package identity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// User is a person who signs in. Users are never hard-deleted (Deactivate instead).
type User struct {
	ID                 int64
	Username           string
	DisplayName        string
	Email              string // "" = none
	Role               Role
	MustChangePassword bool
	TOTPEnabled        bool
	DisabledAt         *time.Time
	LastSignInAt       *time.Time
	PasswordChangedAt  time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// Active reports whether the user can sign in.
func (u User) Active() bool { return u.DisabledAt == nil }

const userCols = `u.id, u.username, u.display_name, u.email, u.role, u.must_change_password, u.disabled_at,
	u.last_sign_in_at, u.password_changed_at, u.created_at, u.updated_at,
	EXISTS (SELECT 1 FROM user_totp t WHERE t.user_id = u.id AND t.confirmed_at IS NOT NULL)`

type rowScanner interface{ Scan(dest ...any) error }

func scanUser(r rowScanner) (User, error) {
	var u User
	var email sql.NullString
	var role string
	var must, totp int
	var disabled, last sql.NullInt64
	var pwAt, created, updated int64
	if err := r.Scan(&u.ID, &u.Username, &u.DisplayName, &email, &role, &must, &disabled, &last, &pwAt,
		&created, &updated, &totp); err != nil {
		return User{}, err
	}
	u.Email = email.String
	u.Role = Role(role)
	u.MustChangePassword = must == 1
	u.TOTPEnabled = totp == 1
	if disabled.Valid {
		u.DisabledAt = optTime(&disabled.Int64)
	}
	if last.Valid {
		u.LastSignInAt = optTime(&last.Int64)
	}
	u.PasswordChangedAt, u.CreatedAt, u.UpdatedAt = fromMs(pwAt), fromMs(created), fromMs(updated)
	return u, nil
}

func getUser(ctx context.Context, q bun.IDB, where string, arg any) (User, error) {
	u, err := scanUser(q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users u WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// GetUser returns the user with id.
func (s *Service) GetUser(ctx context.Context, id int64) (User, error) {
	return getUser(ctx, s.db.Read(), "u.id = ?", id)
}

// GetUserByUsername returns the user with username (case-insensitive).
func (s *Service) GetUserByUsername(ctx context.Context, username string) (User, error) {
	return getUser(ctx, s.db.Read(), "u.username = ?", normaliseUsername(username))
}

// ListUsers returns every user, active first, then by username. One org has tens of members, so no paging.
func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+userCols+` FROM users u
		ORDER BY u.disabled_at IS NOT NULL, u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers returns the number of users (any state).
func (s *Service) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func normaliseUsername(u string) string { return strings.ToLower(strings.TrimSpace(u)) }

func validateUsername(u string) error {
	if !usernameRE.MatchString(u) {
		return fmt.Errorf("%w: username must be 1-64 lower-case letters, digits, dots, dashes or underscores, starting with a letter or digit", ErrInvalid)
	}
	return nil
}

func normaliseEmail(e string) (string, error) {
	e = strings.ToLower(strings.TrimSpace(e))
	if e == "" {
		return "", nil
	}
	at := strings.IndexByte(e, '@')
	if len(e) > 254 || at < 1 || at == len(e)-1 || strings.ContainsAny(e, " \t\r\n<>") {
		return "", fmt.Errorf("%w: e-mail address is not valid", ErrInvalid)
	}
	return e, nil
}

func validateDisplayName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if c := utf8.RuneCountInString(n); c < 1 || len(n) > 100 || !utf8.ValidString(n) {
		return "", fmt.Errorf("%w: display name must be 1-100 bytes of text", ErrInvalid)
	}
	return n, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// NewUser is what an admin enters to create a member.
type NewUser struct {
	Username    string
	DisplayName string // "" = the username
	Email       string // optional
	Role        Role
}

// CreateUser creates a user with a random temporary password, which is returned once and must be changed at
// the first sign-in (D24). Admin only; creating another admin also needs re-authentication.
func (s *Service) CreateUser(ctx context.Context, p Principal, nu NewUser) (User, string, error) {
	if err := s.requireAdmin(p); err != nil {
		return User{}, "", err
	}
	if nu.Role == RoleAdmin {
		if err := s.requireReauth(p); err != nil {
			return User{}, "", err
		}
	}
	temp := NewTempPassword()
	u, err := s.createUser(ctx, p.Actor(), nu, temp, true)
	return u, temp, err
}

func (s *Service) createUser(ctx context.Context, actor activity.Actor, nu NewUser, password string, mustChange bool) (User, error) {
	username := normaliseUsername(nu.Username)
	if err := validateUsername(username); err != nil {
		return User{}, err
	}
	if nu.DisplayName == "" {
		nu.DisplayName = username
	}
	display, err := validateDisplayName(nu.DisplayName)
	if err != nil {
		return User{}, err
	}
	email, err := normaliseEmail(nu.Email)
	if err != nil {
		return User{}, err
	}
	if !nu.Role.valid() {
		return User{}, fmt.Errorf("%w: role must be admin or member", ErrInvalid)
	}
	hash, err := HashPassword(password, s.argon)
	if err != nil {
		return User{}, err
	}
	var u User
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if err := checkUnique(ctx, tx, 0, username, email); err != nil {
			return err
		}
		now := s.now()
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO users (username, display_name, email, role, password_hash,
			must_change_password, password_changed_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			username, display, nullStr(email), string(nu.Role), hash, b2i(mustChange), ms(now), ms(now), ms(now)).Scan(&id); err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, now, actor, activity.Entry{
			Action: "user.create", TargetType: "user", TargetID: id,
			Details: map[string]any{"username": username, "role": string(nu.Role)},
		}); err != nil {
			return err
		}
		u, err = getUser(ctx, tx, "u.id = ?", id)
		return err
	})
	return u, err
}

func checkUnique(ctx context.Context, tx bun.IDB, selfID int64, username, email string) error {
	if username != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE username = ? AND id <> ?`, username, selfID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrUsernameTaken
		}
	}
	if email != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE email = ? AND id <> ?`, email, selfID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrEmailTaken
		}
	}
	return nil
}

// ProfileUpdate changes a user's own display name or e-mail; nil fields are left alone.
type ProfileUpdate struct {
	DisplayName *string
	Email       *string // "" clears it
}

// UpdateProfile changes the display name or e-mail of userID: the user themself or an admin.
func (s *Service) UpdateProfile(ctx context.Context, p Principal, userID int64, up ProfileUpdate) (User, error) {
	if !p.IsSystem() && p.UserID != userID && !p.IsAdmin() {
		return User{}, ErrForbidden
	}
	var u User
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		cur, err := getUser(ctx, tx, "u.id = ?", userID)
		if err != nil {
			return err
		}
		details := map[string]any{}
		display, email := cur.DisplayName, cur.Email
		if up.DisplayName != nil {
			if display, err = validateDisplayName(*up.DisplayName); err != nil {
				return err
			}
			if display != cur.DisplayName {
				details["display_name"] = map[string]any{"from": cur.DisplayName, "to": display}
			}
		}
		if up.Email != nil {
			if email, err = normaliseEmail(*up.Email); err != nil {
				return err
			}
			if email != cur.Email {
				if err := checkUnique(ctx, tx, userID, "", email); err != nil {
					return err
				}
				details["email_changed"] = true // the address itself is personal data: not copied into the log
			}
		}
		if len(details) == 0 {
			u = cur
			return nil
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = ?, email = ?, updated_at = ? WHERE id = ?`,
			display, nullStr(email), ms(now), userID); err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "user.update", TargetType: "user", TargetID: userID, Details: details,
		}); err != nil {
			return err
		}
		u, err = getUser(ctx, tx, "u.id = ?", userID)
		return err
	})
	return u, err
}

// ChangePassword sets a new password for the signed-in user after checking the current one. It clears the
// forced change and signs out every other session of the user. A wrong current password counts towards the
// lockout.
func (s *Service) ChangePassword(ctx context.Context, sess *Session, current, next string) error {
	if sess == nil {
		return ErrSessionInvalid
	}
	hash, err := s.passwordHash(ctx, sess.User.ID)
	if err != nil {
		return err
	}
	if err := s.checkLock(ctx, sess.User.Username, sess.IP); err != nil {
		return err
	}
	ok, err := VerifyPassword(hash, current)
	if err != nil {
		return err
	}
	if !ok {
		return s.failure(ctx, failure{user: &sess.User, username: sess.User.Username, ip: sess.IP, action: "user.password_change_failed", reason: "wrong current password"}, ErrInvalidCredentials)
	}
	if err := checkPasswordPolicy(next, sess.User.Username, s.policy.MinPasswordLength); err != nil {
		return err
	}
	if same, _ := VerifyPassword(hash, next); same {
		return fmt.Errorf("%w: choose a password different from the current one", ErrWeakPassword)
	}
	newHash, err := HashPassword(next, s.argon)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, must_change_password = 0,
			password_changed_at = ?, updated_at = ? WHERE id = ?`, newHash, ms(now), ms(now), sess.User.ID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id_hash <> ?`, sess.User.ID, sess.idHash)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		return activity.Record(ctx, tx, now, sess.Principal(sess.Via).Actor(), activity.Entry{
			Action: "user.password_change", TargetType: "user", TargetID: sess.User.ID,
			Details: map[string]any{"forced": sess.User.MustChangePassword, "other_sessions_revoked": n},
		})
	})
}

func (s *Service) passwordHash(ctx context.Context, userID int64) (string, error) {
	var h string
	err := s.db.Read().QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return h, err
}

// ResetPassword gives userID a new random temporary password (returned once), forces a change at the next
// sign-in, signs out all their sessions and lifts a lockout of the username. Admin with re-authentication.
func (s *Service) ResetPassword(ctx context.Context, p Principal, userID int64) (string, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return "", err
	}
	return s.resetPassword(ctx, p.Actor(), "u.id = ?", userID)
}

func (s *Service) resetPassword(ctx context.Context, actor activity.Actor, where string, arg any) (string, error) {
	u, err := getUser(ctx, s.db.Read(), where, arg)
	if err != nil {
		return "", err
	}
	temp := NewTempPassword()
	hash, err := HashPassword(temp, s.argon)
	if err != nil {
		return "", err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, must_change_password = 1,
			password_changed_at = ?, updated_at = ? WHERE id = ?`, hash, ms(now), ms(now), u.ID); err != nil {
			return err
		}
		n, err := deleteSessions(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if err := clearUserThrottle(ctx, tx, u.Username); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, actor, activity.Entry{
			Action: "user.password_reset", TargetType: "user", TargetID: u.ID,
			Details: map[string]any{"username": u.Username, "sessions_revoked": n},
		})
	})
	return temp, err
}

func deleteSessions(ctx context.Context, tx bun.Tx, userID int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sign_in_challenges WHERE user_id = ?`, userID); err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// activeAdmins counts active admins other than exceptID.
func activeAdmins(ctx context.Context, tx bun.IDB, exceptID int64) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE role = 'admin' AND disabled_at IS NULL AND id <> ?`, exceptID).Scan(&n)
	return n, err
}

// ChangeRole sets userID's role. Admin with re-authentication; the last active admin cannot be demoted.
func (s *Service) ChangeRole(ctx context.Context, p Principal, userID int64, role Role) (User, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return User{}, err
	}
	if !role.valid() {
		return User{}, fmt.Errorf("%w: role must be admin or member", ErrInvalid)
	}
	var u User
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		cur, err := getUser(ctx, tx, "u.id = ?", userID)
		if err != nil {
			return err
		}
		if cur.Role == role {
			u = cur
			return nil
		}
		if cur.Role == RoleAdmin && cur.Active() {
			n, err := activeAdmins(ctx, tx, userID)
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrLastAdmin
			}
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE users SET role = ?, updated_at = ? WHERE id = ?`, string(role), ms(now), userID); err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "user.role_change", TargetType: "user", TargetID: userID,
			Details: map[string]any{"username": cur.Username, "from": string(cur.Role), "to": string(role)},
		}); err != nil {
			return err
		}
		u, err = getUser(ctx, tx, "u.id = ?", userID)
		return err
	})
	if err == nil {
		s.userChanged(userID) // cached tokens carry the creator's role (tokens.Principal.CreatorAdmin)
	}
	return u, err
}

// Deactivate stops userID from signing in and signs out all their sessions. The row stays (issues and
// activity point at it). Admin with re-authentication; the last active admin cannot be deactivated.
func (s *Service) Deactivate(ctx context.Context, p Principal, userID int64) (User, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return User{}, err
	}
	var u User
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		cur, err := getUser(ctx, tx, "u.id = ?", userID)
		if err != nil {
			return err
		}
		if !cur.Active() {
			u = cur
			return nil
		}
		if cur.Role == RoleAdmin {
			n, err := activeAdmins(ctx, tx, userID)
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrLastAdmin
			}
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE users SET disabled_at = ?, updated_at = ? WHERE id = ?`, ms(now), ms(now), userID); err != nil {
			return err
		}
		n, err := deleteSessions(ctx, tx, userID)
		if err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "user.deactivate", TargetType: "user", TargetID: userID,
			Details: map[string]any{"username": cur.Username, "sessions_revoked": n},
		}); err != nil {
			return err
		}
		u, err = getUser(ctx, tx, "u.id = ?", userID)
		return err
	})
	if err == nil {
		s.userChanged(userID)
	}
	return u, err
}

// Reactivate lets a deactivated user sign in again. Admin with re-authentication.
func (s *Service) Reactivate(ctx context.Context, p Principal, userID int64) (User, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return User{}, err
	}
	var u User
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		cur, err := getUser(ctx, tx, "u.id = ?", userID)
		if err != nil {
			return err
		}
		if cur.Active() {
			u = cur
			return nil
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE users SET disabled_at = NULL, updated_at = ? WHERE id = ?`, ms(now), userID); err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "user.reactivate", TargetType: "user", TargetID: userID,
			Details: map[string]any{"username": cur.Username},
		}); err != nil {
			return err
		}
		u, err = getUser(ctx, tx, "u.id = ?", userID)
		return err
	})
	if err == nil {
		s.userChanged(userID)
	}
	return u, err
}

// OnUserChange registers fn, called after a user is deactivated, reactivated or changes role, so caches keyed by user
// (the tokens service) drop what they hold. Wiring only; not safe to call once serving.
func (s *Service) OnUserChange(fn func(userID int64)) { s.userHooks = append(s.userHooks, fn) }

func (s *Service) userChanged(userID int64) {
	for _, fn := range s.userHooks {
		fn(userID)
	}
}

// UserExists reports whether userID is an active user (workflow: assignees and ownership rules).
func (s *Service) UserExists(ctx context.Context, userID int64) (bool, error) {
	return s.UserActive(ctx, userID)
}

// UserActive reports whether userID exists and is not deactivated (tokens: a disabled creator's tokens
// stop working).
func (s *Service) UserActive(ctx context.Context, userID int64) (bool, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM users WHERE id = ? AND disabled_at IS NULL`, userID).Scan(&n)
	return n > 0, err
}

// UserIsAdmin reports whether userID is an active admin (tokens: admin rights follow the token's creator).
func (s *Service) UserIsAdmin(ctx context.Context, userID int64) (bool, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM users WHERE id = ? AND role = 'admin' AND disabled_at IS NULL`,
		userID).Scan(&n)
	return n > 0, err
}
