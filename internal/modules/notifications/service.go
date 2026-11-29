package notifications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/db"
)

// Errors. Callers map them to HTTP/MCP codes.
var (
	ErrNotFound       = errors.New("notifications: not found")
	ErrInvalid        = errors.New("notifications: invalid request")
	ErrConflict       = errors.New("notifications: conflict")
	ErrAgentForbidden = errors.New("notifications: agents may not do this (D16)")
)

// Recipient is a person notifications can e-mail.
type Recipient struct {
	ID     int64
	Name   string
	Email  string // "" = none
	Active bool
}

// UserDirectory is the identity port: who a user is and their address. Adapt identity.Service.GetUser /
// ListUsers in the composition root.
type UserDirectory interface {
	Recipient(ctx context.Context, userID int64) (Recipient, error)
	Recipients(ctx context.Context) ([]Recipient, error)
}

// BrandingSource returns the current notification branding (BuildBrand over identity.GetBranding).
type BrandingSource interface {
	NotificationBrand(ctx context.Context) (Brand, error)
}

// StaticBrand is a BrandingSource that always returns itself (tests, or before identity is wired).
type StaticBrand Brand

// NotificationBrand implements BrandingSource.
func (b StaticBrand) NotificationBrand(context.Context) (Brand, error) { return Brand(b), nil }

// Deps are the service's dependencies. DB, Sealer and Adapters are required.
type Deps struct {
	DB       *db.DB
	Clock    clock.Clock
	Logger   *slog.Logger
	Sealer   Sealer
	Adapters map[string]Adapter // OpenAll(env)
	Users    UserDirectory      // nil: personal e-mails are skipped
	Branding BrandingSource     // nil: BuildBrand("Telltale", nil, BaseURL, "")
	BaseURL  string             // config.BaseURL()
	// MaxAttempts per delivery (notifications.max_attempts); 0 = 6.
	MaxAttempts int
	// Retention of the delivery log (notifications.delivery_log_retention); 0 = 30 days.
	Retention time.Duration
	// SendTimeout of one attempt (notifications.send_timeout); 0 = 10s.
	SendTimeout time.Duration
	// Workers is the number of concurrent deliveries; 0 = 4.
	Workers int
}

// Service owns channels, the delivery log and worker, personal preferences and the digest. Every write goes
// through db.Write; channel and preference changes record an activity_log row in the same transaction (D18).
type Service struct {
	d   Deps
	db  *db.DB
	clk clock.Clock
	log *slog.Logger

	wake     chan struct{}
	mu       sync.Mutex
	inFlight map[int64]bool
}

// New returns the service.
func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Sealer == nil || len(d.Adapters) == 0 {
		return nil, errors.New("notifications: DB, Sealer and Adapters are required")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 6
	}
	if d.Retention <= 0 {
		d.Retention = 30 * 24 * time.Hour
	}
	if d.SendTimeout <= 0 {
		d.SendTimeout = 10 * time.Second
	}
	if d.Workers <= 0 {
		d.Workers = 4
	}
	if d.Branding == nil {
		d.Branding = StaticBrand(BuildBrand("Telltale", nil, d.BaseURL, ""))
	}
	return &Service{d: d, db: d.DB, clk: d.Clock, log: d.Logger, wake: make(chan struct{}, 1), inFlight: map[int64]bool{}}, nil
}

func (s *Service) now() time.Time { return s.clk.Now() }

func validActor(a activity.Actor) error {
	if err := a.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// ---- Channels ----

// Channel is a configured channel as the API shows it: non-secret settings with their values, secret ones
// only as set / not set (rule 10).
type Channel struct {
	ID         int64
	Kind       string
	Name       string
	Enabled    bool
	Settings   map[string]string // non-secret fields
	SecretsSet map[string]bool   // secret field key → set
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// NewChannel creates a channel.
type NewChannel struct {
	Kind     string
	Name     string
	Settings map[string]string // every field of the schema, secrets in plain text
	Disabled bool
}

// ChannelUpdate changes a channel; nil fields stay. In Settings, a missing key keeps the stored value
// (secrets included, so a form can leave secrets blank), "" clears it, any other value replaces it.
type ChannelUpdate struct {
	Name     *string
	Enabled  *bool
	Settings map[string]string
}

// Schemas lists the settings schema of every adapter, sorted by kind (for the "add channel" form).
func (s *Service) Schemas() []Schema {
	out := make([]Schema, 0, len(s.d.Adapters))
	for _, k := range slices.Sorted(maps.Keys(s.d.Adapters)) {
		out = append(out, s.d.Adapters[k].Schema())
	}
	return out
}

func channelAAD(id int64) []byte { return []byte("notification_channel:" + strconv.FormatInt(id, 10)) }

// split separates settings into the stored non-secret JSON and the secret map.
func split(sc Schema, all Settings) (plain, secret map[string]string) {
	plain, secret = map[string]string{}, map[string]string{}
	for _, f := range sc.Fields {
		v, ok := all[f.Key]
		if !ok || v == "" {
			continue
		}
		if f.Secret {
			secret[f.Key] = v
		} else {
			plain[f.Key] = v
		}
	}
	return plain, secret
}

func (s *Service) sealSecrets(id int64, secret map[string]string) ([]byte, error) {
	if len(secret) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(secret)
	if err != nil {
		return nil, err
	}
	return s.d.Sealer.Seal(raw, channelAAD(id))
}

func (s *Service) openSecrets(id int64, sealed []byte) (map[string]string, error) {
	out := map[string]string{}
	if len(sealed) == 0 {
		return out, nil
	}
	raw, err := s.d.Sealer.Open(sealed, channelAAD(id))
	if err != nil {
		return nil, err
	}
	return out, json.Unmarshal(raw, &out)
}

type channelRow struct {
	id                   int64
	kind, name, config   string
	secrets              []byte
	enabled              int
	createdAt, updatedAt int64
}

const channelCols = `id, kind, name, config, secrets, is_enabled, created_at, updated_at`

func scanChannel(r interface{ Scan(...any) error }) (channelRow, error) {
	var c channelRow
	err := r.Scan(&c.id, &c.kind, &c.name, &c.config, &c.secrets, &c.enabled, &c.createdAt, &c.updatedAt)
	return c, err
}

func loadChannel(ctx context.Context, q bun.IDB, id int64) (channelRow, error) {
	c, err := scanChannel(q.QueryRowContext(ctx, `SELECT `+channelCols+` FROM notification_channels WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, fmt.Errorf("%w: channel %d", ErrNotFound, id)
	}
	return c, err
}

func (s *Service) toChannel(r channelRow) (Channel, error) {
	c := Channel{ID: r.id, Kind: r.kind, Name: r.name, Enabled: r.enabled == 1, Settings: map[string]string{},
		SecretsSet: map[string]bool{}, CreatedAt: time.UnixMilli(r.createdAt).UTC(), UpdatedAt: time.UnixMilli(r.updatedAt).UTC()}
	if err := json.Unmarshal([]byte(r.config), &c.Settings); err != nil {
		return c, err
	}
	sec, err := s.openSecrets(r.id, r.secrets)
	if err != nil {
		return c, err
	}
	if a, ok := s.d.Adapters[r.kind]; ok {
		for _, f := range a.Schema().Fields {
			if f.Secret {
				c.SecretsSet[f.Key] = sec[f.Key] != ""
			}
		}
	}
	return c, nil
}

// settings returns the full decrypted settings of a channel row (for sending only; never returned by the API).
func (s *Service) settings(r channelRow) (Settings, error) {
	all := Settings{}
	if err := json.Unmarshal([]byte(r.config), &all); err != nil {
		return nil, err
	}
	sec, err := s.openSecrets(r.id, r.secrets)
	if err != nil {
		return nil, err
	}
	maps.Copy(all, sec)
	return all, nil
}

func cleanName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if l := len([]rune(n)); l < 1 || l > 100 {
		return "", fmt.Errorf("%w: name must be 1-100 characters", ErrInvalid)
	}
	return n, nil
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// CreateChannel validates and stores a channel; secrets are sealed before they reach the database.
func (s *Service) CreateChannel(ctx context.Context, a activity.Actor, nc NewChannel) (Channel, error) {
	if err := validActor(a); err != nil {
		return Channel{}, err
	}
	ad, ok := s.d.Adapters[nc.Kind]
	if !ok {
		return Channel{}, fmt.Errorf("%w: unknown channel kind %q", ErrInvalid, nc.Kind)
	}
	name, err := cleanName(nc.Name)
	if err != nil {
		return Channel{}, err
	}
	all := Settings{}
	for k, v := range nc.Settings {
		all[k] = strings.TrimSpace(v)
	}
	if err := ad.Validate(all); err != nil {
		return Channel{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	plain, secret := split(ad.Schema(), all)
	pj, _ := json.Marshal(plain)
	now := s.now().UnixMilli()
	var id int64
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		if err := tx.QueryRowContext(ctx, `INSERT INTO notification_channels (kind, name, config, is_enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?) RETURNING id`, nc.Kind, name, string(pj), b2i(!nc.Disabled), now, now).Scan(&id); err != nil {
			if isUnique(err) {
				return fmt.Errorf("%w: a channel named %q exists", ErrConflict, name)
			}
			return err
		}
		sealed, err := s.sealSecrets(id, secret)
		if err != nil {
			return err
		}
		if sealed != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE notification_channels SET secrets = ? WHERE id = ?`, sealed, id); err != nil {
				return err
			}
		}
		return activity.Record(ctx, tx, time.UnixMilli(now).UTC(), a, activity.Entry{Action: "notification_channel.create",
			TargetType: "notification_channel", TargetID: id,
			Details: map[string]any{"kind": nc.Kind, "name": name, "settings": slices.Sorted(maps.Keys(plain)),
				"secrets": slices.Sorted(maps.Keys(secret))}})
	})
	if err != nil {
		return Channel{}, err
	}
	return s.GetChannel(ctx, id)
}

// UpdateChannel changes a channel. Activity details name the changed keys, never secret values.
func (s *Service) UpdateChannel(ctx context.Context, a activity.Actor, id int64, up ChannelUpdate) (Channel, error) {
	if err := validActor(a); err != nil {
		return Channel{}, err
	}
	now := s.now().UnixMilli()
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		r, err := loadChannel(ctx, tx, id)
		if err != nil {
			return err
		}
		ad, ok := s.d.Adapters[r.kind]
		if !ok {
			return fmt.Errorf("%w: channel kind %q has no adapter", ErrInvalid, r.kind)
		}
		all, err := s.settings(r)
		if err != nil {
			return err
		}
		changed := []string{}
		for k, v := range up.Settings {
			v = strings.TrimSpace(v)
			if all[k] != v {
				changed = append(changed, k)
			}
			if v == "" {
				delete(all, k)
			} else {
				all[k] = v
			}
		}
		if err := ad.Validate(all); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		name := r.name
		if up.Name != nil {
			if name, err = cleanName(*up.Name); err != nil {
				return err
			}
		}
		enabled := r.enabled == 1
		if up.Enabled != nil {
			enabled = *up.Enabled
		}
		plain, secret := split(ad.Schema(), all)
		pj, _ := json.Marshal(plain)
		sealed, err := s.sealSecrets(id, secret)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE notification_channels SET name = ?, config = ?, secrets = ?, is_enabled = ?, updated_at = ?
			WHERE id = ?`, name, string(pj), sealed, b2i(enabled), now, id); err != nil {
			if isUnique(err) {
				return fmt.Errorf("%w: a channel named %q exists", ErrConflict, name)
			}
			return err
		}
		slices.Sort(changed)
		return activity.Record(ctx, tx, time.UnixMilli(now).UTC(), a, activity.Entry{Action: "notification_channel.update",
			TargetType: "notification_channel", TargetID: id,
			Details: map[string]any{"name": name, "enabled": enabled, "changed": changed}})
	})
	if err != nil {
		return Channel{}, err
	}
	return s.GetChannel(ctx, id)
}

// DeleteChannel removes a channel, its deliveries and its place in alert rules (FK cascades). Agents may not
// delete (D16).
func (s *Service) DeleteChannel(ctx context.Context, a activity.Actor, id int64) error {
	if err := validActor(a); err != nil {
		return err
	}
	if a.IsAgent() {
		return ErrAgentForbidden
	}
	now := s.now()
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		r, err := loadChannel(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM notification_channels WHERE id = ?`, id); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, a, activity.Entry{Action: "notification_channel.delete",
			TargetType: "notification_channel", TargetID: id, Details: map[string]any{"kind": r.kind, "name": r.name}})
	})
}

// GetChannel returns one channel.
func (s *Service) GetChannel(ctx context.Context, id int64) (Channel, error) {
	r, err := loadChannel(ctx, s.db.Read(), id)
	if err != nil {
		return Channel{}, err
	}
	return s.toChannel(r)
}

// ListChannels returns every channel by name.
func (s *Service) ListChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.Read().QueryContext(ctx, `SELECT `+channelCols+` FROM notification_channels ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		r, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		c, err := s.toChannel(r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ChannelsExist reports which of ids exist (alert rules check their channel lists with it).
func (s *Service) ChannelsExist(ctx context.Context, ids []int64) (missing []int64, err error) {
	for _, id := range ids {
		var one int
		err := s.db.Read().QueryRowContext(ctx, `SELECT 1 FROM notification_channels WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			missing = append(missing, id)
		} else if err != nil {
			return nil, err
		}
	}
	return missing, nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
