package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Org is the organisation's settings (D17, D21; one org per install, D3).
type Org struct {
	Name                  string
	Slug                  string
	SlugAliases           []string // earlier slugs, still accepted by the sentry-cli endpoints (ResolveOrgSlug)
	Timezone              string
	EventRetentionDays    int
	ActivityRetentionDays int // 0 = keep forever (D18 default)
	AlertThrottleSeconds  int
	Require2FA            bool   // the organisation setting
	Require2FAByConfig    bool   // auth.require_2fa (or the compliance mode) in telltale.yml: shown, not editable
	URL                   string // telltale.yml `url`: read-only here (D21)
	UpdatedAt             time.Time
}

// OrgUpdate changes organisation settings; nil fields are left alone.
type OrgUpdate struct {
	Name                  *string
	Slug                  *string
	Timezone              *string
	EventRetentionDays    *int
	ActivityRetentionDays *int // 0 = keep forever
	AlertThrottleSeconds  *int
	Require2FA            *bool
}

// Maximum number of old slugs kept as aliases.
const maxSlugAliases = 20

var orgSlugRE = regexp.MustCompile(`^[a-z0-9-]{1,50}$`)

type orgRow struct {
	name, slug, aliases, tz, settings string
	eventRet, throttle, req2fa        int
	actRet                            *int64
	updated                           int64
}

func loadOrg(ctx context.Context, q bun.IDB) (orgRow, error) {
	var r orgRow
	err := q.QueryRowContext(ctx, `SELECT name, slug, slug_aliases, timezone, event_retention_days, activity_retention_days,
		alert_throttle_seconds, require_2fa, settings, updated_at FROM organisation WHERE id = 1`).
		Scan(&r.name, &r.slug, &r.aliases, &r.tz, &r.eventRet, &r.actRet, &r.throttle, &r.req2fa, &r.settings, &r.updated)
	return r, err
}

func (s *Service) orgFromRow(r orgRow) (Org, error) {
	o := Org{Name: r.name, Slug: r.slug, Timezone: r.tz, EventRetentionDays: r.eventRet, AlertThrottleSeconds: r.throttle,
		Require2FA: r.req2fa == 1, Require2FAByConfig: s.policy.Require2FA, URL: s.baseURL, UpdatedAt: fromMs(r.updated)}
	if r.actRet != nil {
		o.ActivityRetentionDays = int(*r.actRet)
	}
	if err := json.Unmarshal([]byte(r.aliases), &o.SlugAliases); err != nil {
		return Org{}, fmt.Errorf("organisation.slug_aliases: %w", err)
	}
	return o, nil
}

// GetOrg returns the organisation settings.
func (s *Service) GetOrg(ctx context.Context) (Org, error) {
	r, err := loadOrg(ctx, s.db.Read())
	if err != nil {
		return Org{}, err
	}
	return s.orgFromRow(r)
}

// ResolveOrgSlug reports whether slug is the organisation's slug or one of its aliases (sentry-cli URLs).
func (s *Service) ResolveOrgSlug(ctx context.Context, slug string) (bool, error) {
	o, err := s.GetOrg(ctx)
	if err != nil {
		return false, err
	}
	return slug == o.Slug || slices.Contains(o.SlugAliases, slug), nil
}

// UpdateOrg changes organisation settings. Admin with re-authentication (D24). A slug change keeps the old
// slug as an alias (D17). The activity entry lists each changed field with its old and new value.
func (s *Service) UpdateOrg(ctx context.Context, p Principal, up OrgUpdate) (Org, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return Org{}, err
	}
	var out Org
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		r, err := loadOrg(ctx, tx)
		if err != nil {
			return err
		}
		o, err := s.orgFromRow(r)
		if err != nil {
			return err
		}
		changes := map[string]any{}
		change := func(field string, from, to any) { changes[field] = map[string]any{"from": from, "to": to} }
		next := o
		if up.Name != nil {
			n := strings.TrimSpace(*up.Name)
			if c := utf8.RuneCountInString(n); c < 1 || len(n) > 100 {
				return fmt.Errorf("%w: name must be 1-100 bytes", ErrInvalid)
			}
			if n != o.Name {
				next.Name = n
				change("name", o.Name, n)
			}
		}
		if up.Slug != nil {
			sl := strings.ToLower(strings.TrimSpace(*up.Slug))
			if !orgSlugRE.MatchString(sl) {
				return fmt.Errorf("%w: slug must be 1-50 lower-case letters, digits or dashes", ErrInvalid)
			}
			if sl != o.Slug {
				aliases := slices.DeleteFunc(slices.Clone(o.SlugAliases), func(a string) bool { return a == sl || a == o.Slug })
				aliases = append(aliases, o.Slug)
				if len(aliases) > maxSlugAliases {
					aliases = aliases[len(aliases)-maxSlugAliases:]
				}
				next.Slug, next.SlugAliases = sl, aliases
				change("slug", o.Slug, sl)
			}
		}
		if up.Timezone != nil {
			tz := strings.TrimSpace(*up.Timezone)
			if tz == "" || tz == "Local" {
				return fmt.Errorf("%w: timezone must be an IANA name such as Europe/Berlin or UTC", ErrInvalid)
			}
			if _, err := time.LoadLocation(tz); err != nil {
				return fmt.Errorf("%w: unknown timezone %q", ErrInvalid, tz)
			}
			if tz != o.Timezone {
				next.Timezone = tz
				change("timezone", o.Timezone, tz)
			}
		}
		if up.EventRetentionDays != nil {
			v := *up.EventRetentionDays
			if v < 1 || v > 3650 {
				return fmt.Errorf("%w: event retention must be 1-3650 days", ErrInvalid)
			}
			if v != o.EventRetentionDays {
				next.EventRetentionDays = v
				change("event_retention_days", o.EventRetentionDays, v)
			}
		}
		if up.ActivityRetentionDays != nil {
			v := *up.ActivityRetentionDays
			if v < 0 || v > 36500 {
				return fmt.Errorf("%w: activity retention must be 0 (keep forever) to 36500 days", ErrInvalid)
			}
			if v != o.ActivityRetentionDays {
				next.ActivityRetentionDays = v
				change("activity_retention_days", o.ActivityRetentionDays, v)
			}
		}
		if up.AlertThrottleSeconds != nil {
			v := *up.AlertThrottleSeconds
			if v < 0 || v > 7*24*3600 {
				return fmt.Errorf("%w: alert throttle must be 0-604800 seconds", ErrInvalid)
			}
			if v != o.AlertThrottleSeconds {
				next.AlertThrottleSeconds = v
				change("alert_throttle_seconds", o.AlertThrottleSeconds, v)
			}
		}
		if up.Require2FA != nil && *up.Require2FA != o.Require2FA {
			next.Require2FA = *up.Require2FA
			change("require_2fa", o.Require2FA, next.Require2FA)
		}
		if len(changes) == 0 {
			out = o
			return nil
		}
		aj, err := json.Marshal(next.SlugAliases)
		if err != nil {
			return err
		}
		var actRet any
		if next.ActivityRetentionDays > 0 {
			actRet = next.ActivityRetentionDays
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE organisation SET name = ?, slug = ?, slug_aliases = ?, timezone = ?,
			event_retention_days = ?, activity_retention_days = ?, alert_throttle_seconds = ?, require_2fa = ?, updated_at = ?
			WHERE id = 1`, next.Name, next.Slug, string(aj), next.Timezone, next.EventRetentionDays, actRet,
			next.AlertThrottleSeconds, b2i(next.Require2FA), ms(now)); err != nil {
			return err
		}
		if err := activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "org.update", TargetType: "organisation", TargetID: 1, Details: map[string]any{"changes": changes},
		}); err != nil {
			return err
		}
		next.UpdatedAt = fromMs(ms(now))
		out = next
		return nil
	})
	return out, err
}
