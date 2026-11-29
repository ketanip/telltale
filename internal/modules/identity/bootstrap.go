package identity

import (
	"context"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// BootstrapUsername is the first admin created on first start (D24).
const BootstrapUsername = "admin"

// Bootstrap creates the first admin when there are no users at all: username admin, a random one-time
// password that must be changed at the first sign-in. The password is printed once, through the logger at
// WARN (console / journald), and stored only as its hash. It does nothing (created false) when any user
// exists, so it is safe on every start.
func (s *Service) Bootstrap(ctx context.Context) (created bool, err error) {
	n, err := s.CountUsers(ctx)
	if err != nil || n > 0 {
		return false, err
	}
	temp := NewTempPassword()
	hash, err := HashPassword(temp, s.argon) // outside the transaction: never hold the writer for Argon2
	if err != nil {
		return false, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil || n > 0 {
			return err // another process bootstrapped meanwhile
		}
		now := s.now()
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO users (username, display_name, role, password_hash, must_change_password,
			password_changed_at, created_at, updated_at) VALUES (?, ?, 'admin', ?, 1, ?, ?, ?) RETURNING id`,
			BootstrapUsername, "Administrator", hash, ms(now), ms(now), ms(now)).Scan(&id); err != nil {
			return err
		}
		created = true
		return activity.Record(ctx, tx, now, activity.SystemActor("bootstrap"), activity.Entry{
			Action: "user.create", TargetType: "user", TargetID: id,
			Details: map[string]any{"username": BootstrapUsername, "role": string(RoleAdmin), "first_admin": true},
		})
	})
	if err != nil || !created {
		return false, err
	}
	s.log.Warn("First sign-in: username " + BootstrapUsername + ", one-time password " + temp +
		" (shown only this once; you will choose a new password at first sign-in; lost it? run `telltale admin reset-password`)")
	return true, nil
}

// ResetPasswordOffline is `telltale admin reset-password [user]` (default admin): a new random temporary
// password (returned for printing), a forced change at the next sign-in, every session of the user signed out
// and their lockout lifted. The activity actor is system "cli". It works while the server is stopped.
func (s *Service) ResetPasswordOffline(ctx context.Context, username string) (string, error) {
	if username == "" {
		username = BootstrapUsername
	}
	return s.resetPassword(ctx, activity.SystemActor("cli"), "u.username = ?", normaliseUsername(username))
}
