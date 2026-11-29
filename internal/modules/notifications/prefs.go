package notifications

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Preferences are a person's notification settings (D15). Without a stored row both are on.
type Preferences struct {
	UserID int64
	// EmailAlerts: e-mail me alerts about issues I am assigned to, watch or own.
	EmailAlerts bool
	// WeeklyDigest: send me the weekly summary.
	WeeklyDigest bool
	LastDigestAt *time.Time
	UpdatedAt    time.Time // zero = never saved
}

// PreferencesUpdate changes preferences; nil fields stay.
type PreferencesUpdate struct {
	EmailAlerts  *bool
	WeeklyDigest *bool
}

func loadPrefs(ctx context.Context, q bun.IDB, userID int64) (Preferences, error) {
	p := Preferences{UserID: userID, EmailAlerts: true, WeeklyDigest: true}
	var ea, wd int
	var last sql.NullInt64
	var upd int64
	err := q.QueryRowContext(ctx, `SELECT email_alerts, weekly_digest, last_digest_at, updated_at FROM notification_preferences
		WHERE user_id = ?`, userID).Scan(&ea, &wd, &last, &upd)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.EmailAlerts, p.WeeklyDigest = ea == 1, wd == 1
	p.UpdatedAt = time.UnixMilli(upd).UTC()
	if last.Valid {
		t := time.UnixMilli(last.Int64).UTC()
		p.LastDigestAt = &t
	}
	return p, nil
}

// GetPreferences returns a user's preferences (defaults when never saved).
func (s *Service) GetPreferences(ctx context.Context, userID int64) (Preferences, error) {
	return loadPrefs(ctx, s.db.Read(), userID)
}

// UpdatePreferences saves a user's preferences and records notification_preferences.update. Who may change
// whose preferences (the user, or an admin) is checked by the API layer; agents never change them (D16:
// personal settings belong to the person).
func (s *Service) UpdatePreferences(ctx context.Context, a activity.Actor, userID int64, up PreferencesUpdate) (Preferences, error) {
	if err := validActor(a); err != nil {
		return Preferences{}, err
	}
	if a.IsAgent() {
		return Preferences{}, ErrAgentForbidden
	}
	if userID <= 0 {
		return Preferences{}, ErrInvalid
	}
	now := s.now()
	var out Preferences
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		p, err := loadPrefs(ctx, tx, userID)
		if err != nil {
			return err
		}
		if up.EmailAlerts != nil {
			p.EmailAlerts = *up.EmailAlerts
		}
		if up.WeeklyDigest != nil {
			p.WeeklyDigest = *up.WeeklyDigest
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO notification_preferences (user_id, email_alerts, weekly_digest, updated_at)
			VALUES (?, ?, ?, ?) ON CONFLICT (user_id) DO UPDATE SET email_alerts = excluded.email_alerts,
			weekly_digest = excluded.weekly_digest, updated_at = excluded.updated_at`,
			userID, b2i(p.EmailAlerts), b2i(p.WeeklyDigest), now.UnixMilli()); err != nil {
			return err
		}
		p.UpdatedAt = now.UTC()
		out = p
		return activity.Record(ctx, tx, now, a, activity.Entry{Action: "notification_preferences.update", TargetType: "user",
			TargetID: userID, Details: map[string]any{"email_alerts": p.EmailAlerts, "weekly_digest": p.WeeklyDigest}})
	})
	return out, err
}
