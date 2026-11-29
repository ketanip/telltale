package notifications

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/uptrace/bun"
)

// DigestSource builds the content of the weekly digest (8.4). The SQLite adapter is digestsql.New.
type DigestSource interface {
	// Summary is the org-wide part for [from, to): counts, top, new and regressed issues. URLs absolute.
	Summary(ctx context.Context, from, to time.Time) (Digest, error)
	// Assigned lists up to limit unresolved issues assigned to the user (most recent first) and their total.
	Assigned(ctx context.Context, userID int64, limit int) ([]DigestIssue, int, error)
}

// TimezoneSource returns the organisation's timezone (identity.Org.Timezone).
type TimezoneSource interface {
	Timezone(ctx context.Context) (*time.Location, error)
}

// DigestOptions configure the weekly digest (telltale.yml notifications.digest).
type DigestOptions struct {
	Source   DigestSource
	Timezone TimezoneSource // nil = UTC
	Weekday  time.Weekday   // config.Notifications.DigestWeekday()
	Hour     int            // 0-23
}

// digestWindow is how long after its scheduled time a digest may still go out (the server was down at
// the time). Later than that the week is skipped rather than sent days late.
const digestWindow = 24 * time.Hour

// lastSchedule returns the most recent weekday/hour at or before now, in now's location.
func lastSchedule(now time.Time, wd time.Weekday, hour int) time.Time {
	d := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	for d.Weekday() != wd || d.After(now) {
		d = time.Date(d.Year(), d.Month(), d.Day()-1, hour, 0, 0, 0, now.Location())
	}
	return d
}

// RunDigest checks every minute whether the weekly digest is due and sends it. It returns when ctx is done.
func (s *Service) RunDigest(ctx context.Context, o DigestOptions) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if _, err := s.DigestTick(ctx, o); err != nil && ctx.Err() == nil {
			s.log.Error("notifications: weekly digest", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// DigestTick sends the digest to every active user with an e-mail address and the digest on who has not had
// this week's yet, and returns how many were queued. Each user's digest and their last_digest_at are written
// in one transaction, so a restart never sends twice. Users with nothing to report are marked but not sent.
func (s *Service) DigestTick(ctx context.Context, o DigestOptions) (int, error) {
	if o.Source == nil || s.d.Users == nil {
		return 0, errors.New("notifications: digest needs a DigestSource and a UserDirectory")
	}
	if ad, ok := s.d.Adapters[KindEmail]; ok {
		if e, ok := ad.(*emailAdapter); ok && e.smtp.Host == "" {
			return 0, nil // no SMTP: nothing can be sent, and nothing is marked
		}
	}
	loc := time.UTC
	if o.Timezone != nil {
		l, err := o.Timezone.Timezone(ctx)
		if err != nil {
			return 0, err
		}
		if l != nil {
			loc = l
		}
	}
	now := s.now().In(loc)
	sched := lastSchedule(now, o.Weekday, o.Hour)
	if now.Sub(sched) > digestWindow {
		return 0, nil
	}
	users, err := s.d.Users.Recipients(ctx)
	if err != nil {
		return 0, err
	}
	var summary *Digest
	sent := 0
	for _, u := range users {
		if !u.Active || u.Email == "" {
			continue
		}
		p, err := loadPrefs(ctx, s.db.Read(), u.ID)
		if err != nil {
			return sent, err
		}
		if !p.WeeklyDigest || (p.LastDigestAt != nil && !p.LastDigestAt.Before(sched)) {
			continue
		}
		if summary == nil {
			d, err := o.Source.Summary(ctx, sched.AddDate(0, 0, -7), sched)
			if err != nil {
				return sent, err
			}
			d.From, d.To, d.Timezone = sched.AddDate(0, 0, -7), sched, loc.String()
			summary = &d
		}
		d := *summary
		d.Assigned, d.AssignedNum, err = o.Source.Assigned(ctx, u.ID, 5)
		if err != nil {
			return sent, err
		}
		empty := d.NewIssues == 0 && d.Regressions == 0 && d.Events == 0 && d.AssignedNum == 0
		err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
			if !empty {
				m := Message{Event: "digest", Title: "Your weekly summary", Level: "info", Digest: &d, At: s.now(),
					URL: s.d.BaseURL, Text: "What happened in the week up to " + sched.Format("Monday 2 January 2006") + "."}
				if _, err := s.NotifyTx(ctx, tx, Notification{UserIDs: []int64{u.ID}, Source: SourceDigest, Message: m}); err != nil {
					return err
				}
			}
			return markDigest(ctx, tx, u.ID, sched, s.now())
		})
		if err != nil {
			return sent, err
		}
		if !empty {
			sent++
		}
	}
	if sent > 0 {
		s.Wake()
	}
	return sent, nil
}

func markDigest(ctx context.Context, tx bun.Tx, userID int64, sched, now time.Time) error {
	// last_digest_at is bookkeeping of the system, not a user's change: no activity entry.
	_, err := tx.ExecContext(ctx, `INSERT INTO notification_preferences (user_id, last_digest_at, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET last_digest_at = excluded.last_digest_at`,
		userID, sched.UnixMilli(), now.UnixMilli())
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
