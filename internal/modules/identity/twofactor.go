package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// TOTPSetup is what the setup screen shows: the secret (base32, for manual entry) and the otpauth:// URL for
// the QR code. Neither is stored in clear.
type TOTPSetup struct {
	Secret string
	URL    string
	Issuer string
}

// TwoFactorRequired reports whether 2FA is required for everyone: auth.require_2fa or the organisation's
// require_2fa.
func (s *Service) TwoFactorRequired(ctx context.Context) (bool, error) {
	return s.twoFactorRequired(ctx, s.db.Read())
}

func (s *Service) twoFactorRequired(ctx context.Context, q bun.IDB) (bool, error) {
	if s.policy.Require2FA {
		return true, nil
	}
	var r int
	err := q.QueryRowContext(ctx, `SELECT require_2fa FROM organisation WHERE id = 1`).Scan(&r)
	return r == 1, err
}

// BeginTOTPSetup starts (or restarts) TOTP setup for the signed-in user: a new secret is stored encrypted and
// unconfirmed until ConfirmTOTPSetup. Needs a recent authentication (sign-in counts, ReauthWindow), so a
// stolen idle session cannot enrol an attacker's authenticator.
func (s *Service) BeginTOTPSetup(ctx context.Context, sess *Session) (TOTPSetup, error) {
	if sess == nil {
		return TOTPSetup{}, ErrSessionInvalid
	}
	p := sess.Principal("")
	if err := s.requireReauth(p); err != nil {
		return TOTPSetup{}, err
	}
	issuer, err := s.appName(ctx, s.db.Read())
	if err != nil {
		return TOTPSetup{}, err
	}
	secret := newTOTPSecret()
	sealed, err := s.keys.seal(secret, userAAD(sess.User.ID))
	if err != nil {
		return TOTPSetup{}, err
	}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, _, confirmed, err := s.loadTOTP(ctx, tx, sess.User.ID)
		if err != nil {
			return err
		}
		if confirmed {
			return ErrTOTPAlreadyEnabled
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_totp (user_id, secret_encrypted, created_at, confirmed_at, last_used_step)
			VALUES (?, ?, ?, NULL, 0)
			ON CONFLICT (user_id) DO UPDATE SET secret_encrypted = excluded.secret_encrypted, created_at = excluded.created_at,
				confirmed_at = NULL, last_used_step = 0`, sess.User.ID, sealed, ms(now)); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "user.2fa_setup_start", TargetType: "user", TargetID: sess.User.ID,
		})
	})
	if err != nil {
		return TOTPSetup{}, err
	}
	return TOTPSetup{Secret: b32.EncodeToString(secret), URL: otpauthURL(issuer, sess.User.Username, secret), Issuer: issuer}, nil
}

// ConfirmTOTPSetup turns TOTP on once the user enters a valid code from their app, and returns the 10
// recovery codes (shown once; stored hashed). The code's step is recorded, so it cannot be used again.
func (s *Service) ConfirmTOTPSetup(ctx context.Context, sess *Session, code string) ([]string, error) {
	if sess == nil {
		return nil, ErrSessionInvalid
	}
	var codes []string
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		var sealed []byte
		var conf sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT secret_encrypted, confirmed_at FROM user_totp WHERE user_id = ?`, sess.User.ID).Scan(&sealed, &conf)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTOTPSetupNotStarted
		}
		if err != nil {
			return err
		}
		if conf.Valid {
			return ErrTOTPAlreadyEnabled
		}
		secret, err := s.keys.open(sealed, userAAD(sess.User.ID))
		if err != nil {
			return err
		}
		now := s.now()
		step, ok := verifyTOTP(secret, code, now, 0)
		if !ok {
			return ErrInvalidCode
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_totp SET confirmed_at = ?, last_used_step = ? WHERE user_id = ?`,
			ms(now), step, sess.User.ID); err != nil {
			return err
		}
		if codes, err = s.replaceRecoveryCodes(ctx, tx, sess.User.ID); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, sess.Principal("").Actor(), activity.Entry{
			Action: "user.2fa_enable", TargetType: "user", TargetID: sess.User.ID,
			Details: map[string]any{"recovery_codes": len(codes)},
		})
	})
	if err == nil {
		sess.User.TOTPEnabled = true
		sess.Needs2FASetup = false
	}
	return codes, err
}

func (s *Service) replaceRecoveryCodes(ctx context.Context, tx bun.Tx, userID int64) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	now := s.now()
	codes := make([]string, 0, RecoveryCodeCount)
	for len(codes) < RecoveryCodeCount {
		c := newRecoveryCode()
		res, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, code_hash, created_at) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, userID, s.keys.recoveryHash(userID, c), ms(now))
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 { // a duplicate (astronomically unlikely) is simply drawn again
			codes = append(codes, c)
		}
	}
	return codes, nil
}

// RegenerateRecoveryCodes replaces the user's recovery codes with 10 new ones (shown once). Needs
// re-authentication and TOTP on.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, sess *Session) ([]string, error) {
	if sess == nil {
		return nil, ErrSessionInvalid
	}
	p := sess.Principal("")
	if err := s.requireReauth(p); err != nil {
		return nil, err
	}
	var codes []string
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		_, _, confirmed, err := s.loadTOTP(ctx, tx, sess.User.ID)
		if err != nil {
			return err
		}
		if !confirmed {
			return ErrTOTPNotEnabled
		}
		if codes, err = s.replaceRecoveryCodes(ctx, tx, sess.User.ID); err != nil {
			return err
		}
		return activity.Record(ctx, tx, s.now(), p.Actor(), activity.Entry{
			Action: "user.recovery_codes_regenerate", TargetType: "user", TargetID: sess.User.ID,
		})
	})
	return codes, err
}

// RecoveryCodesLeft returns how many unused recovery codes userID has.
func (s *Service) RecoveryCodesLeft(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID).Scan(&n)
	return n, err
}

// DisableTOTP turns the signed-in user's TOTP off and deletes their recovery codes. Needs re-authentication;
// refused while 2FA is required for everyone.
func (s *Service) DisableTOTP(ctx context.Context, sess *Session) error {
	if sess == nil {
		return ErrSessionInvalid
	}
	p := sess.Principal("")
	if err := s.requireReauth(p); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		req, err := s.twoFactorRequired(ctx, tx)
		if err != nil {
			return err
		}
		if req {
			return ErrTwoFactorRequired
		}
		n, err := removeTOTP(ctx, tx, sess.User.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrTOTPNotEnabled
		}
		sess.User.TOTPEnabled = false
		return activity.Record(ctx, tx, s.now(), p.Actor(), activity.Entry{
			Action: "user.2fa_disable", TargetType: "user", TargetID: sess.User.ID,
		})
	})
}

func removeTOTP(ctx context.Context, tx bun.Tx, userID int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM user_totp WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ResetTOTP removes another user's TOTP and recovery codes (they lost their device) and signs them out, so
// their next sign-in is password only (and, when 2FA is required, goes straight to setup). Admin with
// re-authentication.
func (s *Service) ResetTOTP(ctx context.Context, p Principal, userID int64) error {
	if err := s.requireAdminReauth(p); err != nil {
		return err
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		u, err := getUser(ctx, tx, "u.id = ?", userID)
		if err != nil {
			return err
		}
		n, err := removeTOTP(ctx, tx, userID)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrTOTPNotEnabled
		}
		revoked, err := deleteSessions(ctx, tx, userID)
		if err != nil {
			return err
		}
		return activity.Record(ctx, tx, s.now(), p.Actor(), activity.Entry{
			Action: "user.2fa_reset", TargetType: "user", TargetID: userID,
			Details: map[string]any{"username": u.Username, "sessions_revoked": revoked},
		})
	})
}
