package identity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/uptrace/bun"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// Branding (D25): app name, colours (light and dark, applied by overriding theme CSS variables), sign-in page
// text and images. Text and colours live in organisation.settings under "branding"; images in
// branding_assets. Both are in SQLite, so they are backed up with the database.

// DefaultAppName is the app name when none is set.
const DefaultAppName = "Telltale"

// Asset kinds.
const (
	AssetLogoLight = "logo_light"
	AssetLogoDark  = "logo_dark"
	AssetFavicon   = "favicon"
)

// MaxAssetBytes is the size limit of one branding image (D25).
const MaxAssetBytes = 512 * 1024

// Content types accepted for branding images.
const (
	TypePNG = "image/png"
	TypeSVG = "image/svg+xml"
	TypeICO = "image/x-icon"
)

// Colours are brand colours as #rrggbb; "" means the theme default.
type Colours struct {
	PrimaryLight string `json:"primary_light,omitempty"`
	PrimaryDark  string `json:"primary_dark,omitempty"`
	AccentLight  string `json:"accent_light,omitempty"`
	AccentDark   string `json:"accent_dark,omitempty"`
}

// Branding is the current branding.
type Branding struct {
	AppName    string    `json:"app_name,omitempty"` // effective: DefaultAppName when unset
	Colours    Colours   `json:"colours"`
	SignInText string    `json:"sign_in_text,omitempty"`
	Assets     []Asset   `json:"-"` // metadata only (no Bytes)
	UpdatedAt  time.Time `json:"-"`
}

// Asset is a branding image. Bytes is filled only by GetAsset.
type Asset struct {
	Kind        string
	ContentType string
	SHA256      string // hex; use as the ETag
	Size        int
	UpdatedAt   time.Time
	Bytes       []byte
}

// BrandingUpdate changes branding text and colours; nil fields are left alone. Empty strings reset to the
// default.
type BrandingUpdate struct {
	AppName    *string
	SignInText *string
	Colours    *Colours
}

// Background colours the brand colours are checked against: the theme's light and dark page backgrounds.
const (
	LightBackground = "#ffffff"
	DarkBackground  = "#0a0a0a"
)

// Contrast thresholds (WCAG 2.2): 3:1 for UI components and large text (1.4.11), 4.5:1 for body text (1.4.3).
const (
	MinUIContrast   = 3.0
	MinTextContrast = 4.5
)

// ContrastCheck is the result for one brand colour.
type ContrastCheck struct {
	Field        string  // primary_light, …
	Colour       string  // #rrggbb
	Background   string  // the page background it was checked against
	Ratio        float64 // colour against background
	Foreground   string  // #ffffff or #000000: the text colour to put on this colour (higher contrast)
	ForegroundCR float64 // contrast of Foreground on Colour (always >= 4.5)
	TextOK       bool    // Ratio >= 4.5: usable for text (links) on the page background, not only for UI
}

func readSettings(raw string) (map[string]json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("organisation.settings: %w", err)
	}
	return m, nil
}

func brandingFromSettings(raw string) (Branding, error) {
	m, err := readSettings(raw)
	if err != nil {
		return Branding{}, err
	}
	var b Branding
	if v, ok := m["branding"]; ok {
		if err := json.Unmarshal(v, &b); err != nil {
			return Branding{}, fmt.Errorf("organisation.settings.branding: %w", err)
		}
	}
	return b, nil
}

func (s *Service) appName(ctx context.Context, q bun.IDB) (string, error) {
	r, err := loadOrg(ctx, q)
	if err != nil {
		return "", err
	}
	b, err := brandingFromSettings(r.settings)
	if err != nil {
		return "", err
	}
	if b.AppName == "" {
		return DefaultAppName, nil
	}
	return b.AppName, nil
}

// GetBranding returns the branding with image metadata. AppName is DefaultAppName when unset.
func (s *Service) GetBranding(ctx context.Context) (Branding, error) {
	r, err := loadOrg(ctx, s.db.Read())
	if err != nil {
		return Branding{}, err
	}
	b, err := brandingFromSettings(r.settings)
	if err != nil {
		return Branding{}, err
	}
	if b.AppName == "" {
		b.AppName = DefaultAppName
	}
	b.UpdatedAt = fromMs(r.updated)
	rows, err := s.db.Read().QueryContext(ctx, `SELECT kind, content_type, sha256, length(bytes), updated_at FROM branding_assets ORDER BY kind`)
	if err != nil {
		return Branding{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Asset
		var sum []byte
		var up int64
		if err := rows.Scan(&a.Kind, &a.ContentType, &sum, &a.Size, &up); err != nil {
			return Branding{}, err
		}
		a.SHA256, a.UpdatedAt = hex.EncodeToString(sum), fromMs(up)
		b.Assets = append(b.Assets, a)
	}
	return b, rows.Err()
}

// UpdateBranding changes app name, sign-in text and colours. Admin with re-authentication. Every colour must
// reach 3:1 against its mode's page background (WCAG 1.4.11); the checks are returned for the UI (which text
// colour to use on each, and whether it is also fine for text).
func (s *Service) UpdateBranding(ctx context.Context, p Principal, up BrandingUpdate) (Branding, []ContrastCheck, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return Branding{}, nil, err
	}
	var checks []ContrastCheck
	err := s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		r, err := loadOrg(ctx, tx)
		if err != nil {
			return err
		}
		settings, err := readSettings(r.settings)
		if err != nil {
			return err
		}
		cur, err := brandingFromSettings(r.settings)
		if err != nil {
			return err
		}
		next := cur
		changed := []string{}
		if up.AppName != nil {
			n := strings.TrimSpace(*up.AppName)
			if utf8.RuneCountInString(n) > 50 || strings.ContainsAny(n, "<>\r\n") {
				return fmt.Errorf("%w: app name must be at most 50 characters, on one line, without < or >", ErrInvalid)
			}
			if n == DefaultAppName {
				n = ""
			}
			if n != cur.AppName {
				next.AppName = n
				changed = append(changed, "app_name")
			}
		}
		if up.SignInText != nil {
			t := strings.TrimSpace(*up.SignInText)
			if utf8.RuneCountInString(t) > 1000 || !utf8.ValidString(t) {
				return fmt.Errorf("%w: sign-in text must be at most 1000 characters", ErrInvalid)
			}
			if t != cur.SignInText {
				next.SignInText = t
				changed = append(changed, "sign_in_text")
			}
		}
		if up.Colours != nil {
			c, ch, err := checkColours(*up.Colours)
			if err != nil {
				return err
			}
			checks = ch
			if c != cur.Colours {
				next.Colours = c
				changed = append(changed, "colours")
			}
		}
		if len(changed) == 0 {
			return nil
		}
		bj, err := json.Marshal(next)
		if err != nil {
			return err
		}
		settings["branding"] = bj
		sj, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.ExecContext(ctx, `UPDATE organisation SET settings = ?, updated_at = ? WHERE id = 1`, string(sj), ms(now)); err != nil {
			return err
		}
		details := map[string]any{"changed": changed}
		if slices.Contains(changed, "app_name") {
			details["app_name"] = map[string]any{"from": cur.AppName, "to": next.AppName}
		}
		if slices.Contains(changed, "colours") {
			details["colours"] = map[string]any{"from": cur.Colours, "to": next.Colours}
		}
		return activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "branding.update", TargetType: "organisation", TargetID: 1, Details: details,
		})
	})
	if err != nil {
		return Branding{}, nil, err
	}
	b, err := s.GetBranding(ctx)
	return b, checks, err
}

// checkColours normalises every colour and checks its contrast; the error names every failing colour.
func checkColours(c Colours) (Colours, []ContrastCheck, error) {
	fields := []struct {
		name string
		v    *string
		bg   string
	}{
		{"primary_light", &c.PrimaryLight, LightBackground},
		{"primary_dark", &c.PrimaryDark, DarkBackground},
		{"accent_light", &c.AccentLight, LightBackground},
		{"accent_dark", &c.AccentDark, DarkBackground},
	}
	var checks []ContrastCheck
	var errs []error
	for _, f := range fields {
		if strings.TrimSpace(*f.v) == "" {
			*f.v = ""
			continue
		}
		hexc, err := normaliseHex(*f.v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.name, err))
			continue
		}
		*f.v = hexc
		ch := Contrast(f.name, hexc, f.bg)
		checks = append(checks, ch)
		if ch.Ratio < MinUIContrast {
			errs = append(errs, fmt.Errorf("%s %s has contrast %.2f:1 against the page background %s; it needs at least %.0f:1",
				f.name, hexc, ch.Ratio, f.bg, MinUIContrast))
		}
	}
	if len(errs) > 0 {
		return Colours{}, checks, fmt.Errorf("%w: %w", ErrInvalid, errors.Join(errs...))
	}
	return c, checks, nil
}

// normaliseHex accepts #rgb or #rrggbb (any case) and returns #rrggbb lower case.
func normaliseHex(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !strings.HasPrefix(s, "#") {
		return "", errors.New("colour must be #rgb or #rrggbb")
	}
	h := s[1:]
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return "", errors.New("colour must be #rgb or #rrggbb")
	}
	if _, err := strconv.ParseUint(h, 16, 32); err != nil {
		return "", errors.New("colour must be #rgb or #rrggbb")
	}
	return "#" + h, nil
}

// RelativeLuminance is the WCAG 2.x relative luminance of #rrggbb.
func RelativeLuminance(hexc string) float64 {
	v, _ := strconv.ParseUint(strings.TrimPrefix(hexc, "#"), 16, 32)
	ch := func(c uint64) float64 {
		x := float64(c) / 255
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(v>>16&0xff) + 0.7152*ch(v>>8&0xff) + 0.0722*ch(v&0xff)
}

// ContrastRatio is the WCAG contrast ratio of two #rrggbb colours (1 to 21).
func ContrastRatio(a, b string) float64 {
	la, lb := RelativeLuminance(a), RelativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// Contrast checks colour against background and picks the text colour for it.
func Contrast(field, colour, background string) ContrastCheck {
	ch := ContrastCheck{Field: field, Colour: colour, Background: background, Ratio: ContrastRatio(colour, background)}
	w, k := ContrastRatio(colour, "#ffffff"), ContrastRatio(colour, "#000000")
	if w >= k {
		ch.Foreground, ch.ForegroundCR = "#ffffff", w
	} else {
		ch.Foreground, ch.ForegroundCR = "#000000", k
	}
	ch.TextOK = ch.Ratio >= MinTextContrast
	return ch
}

// sniffImage returns the content type of data and the bytes to store (SVG is sanitised).
func sniffImage(kind string, data []byte) (string, []byte, error) {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return TypePNG, data, nil
	case len(data) >= 6 && bytes.Equal(data[:4], []byte{0, 0, 1, 0}) && (data[4] != 0 || data[5] != 0):
		if kind != AssetFavicon {
			return "", nil, fmt.Errorf("%w: ICO is accepted for the favicon only", ErrBadImage)
		}
		return TypeICO, data, nil
	}
	clean, err := SanitizeSVG(data)
	if err != nil {
		return "", nil, err
	}
	return TypeSVG, clean, nil
}

func validKind(k string) bool { return k == AssetLogoLight || k == AssetLogoDark || k == AssetFavicon }

// SetAsset stores a branding image of kind (logo_light, logo_dark, favicon). The type is detected from the
// bytes (never from the client): PNG, SVG (sanitised) or, for the favicon, ICO; at most MaxAssetBytes.
// Admin with re-authentication.
func (s *Service) SetAsset(ctx context.Context, p Principal, kind string, data []byte) (Asset, error) {
	if err := s.requireAdminReauth(p); err != nil {
		return Asset{}, err
	}
	if !validKind(kind) {
		return Asset{}, fmt.Errorf("%w: unknown image kind %q", ErrInvalid, kind)
	}
	if len(data) == 0 || len(data) > MaxAssetBytes {
		return Asset{}, fmt.Errorf("%w: image must be 1 byte to 512 KB", ErrBadImage)
	}
	ct, clean, err := sniffImage(kind, data)
	if err != nil {
		return Asset{}, err
	}
	if len(clean) > MaxAssetBytes {
		return Asset{}, fmt.Errorf("%w: image must be at most 512 KB", ErrBadImage)
	}
	sum := sha256.Sum256(clean)
	a := Asset{Kind: kind, ContentType: ct, SHA256: hex.EncodeToString(sum[:]), Size: len(clean)}
	err = s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		now := s.now()
		a.UpdatedAt = fromMs(ms(now))
		if _, err := tx.ExecContext(ctx, `INSERT INTO branding_assets (kind, content_type, sha256, bytes, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (kind) DO UPDATE SET content_type = excluded.content_type, sha256 = excluded.sha256,
				bytes = excluded.bytes, updated_at = excluded.updated_at`, kind, ct, sum[:], clean, ms(now)); err != nil {
			return err
		}
		return activity.Record(ctx, tx, now, p.Actor(), activity.Entry{
			Action: "branding.asset_set", TargetType: "organisation", TargetID: 1,
			Details: map[string]any{"kind": kind, "content_type": ct, "bytes": len(clean), "sha256": a.SHA256,
				"sanitised": ct == TypeSVG && !bytes.Equal(clean, data)},
		})
	})
	return a, err
}

// DeleteAsset removes a branding image (the default comes back). Admin with re-authentication.
func (s *Service) DeleteAsset(ctx context.Context, p Principal, kind string) error {
	if err := s.requireAdminReauth(p); err != nil {
		return err
	}
	if !validKind(kind) {
		return fmt.Errorf("%w: unknown image kind %q", ErrInvalid, kind)
	}
	return s.db.Write(ctx, func(ctx context.Context, tx bun.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM branding_assets WHERE kind = ?`, kind)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return activity.Record(ctx, tx, s.now(), p.Actor(), activity.Entry{
			Action: "branding.asset_delete", TargetType: "organisation", TargetID: 1, Details: map[string]any{"kind": kind},
		})
	})
}

// GetAsset returns a branding image with its bytes (public: the sign-in page shows it).
func (s *Service) GetAsset(ctx context.Context, kind string) (Asset, error) {
	if !validKind(kind) {
		return Asset{}, ErrNotFound
	}
	var a Asset
	var sum []byte
	var up int64
	err := s.db.Read().QueryRowContext(ctx, `SELECT kind, content_type, sha256, bytes, updated_at FROM branding_assets WHERE kind = ?`, kind).
		Scan(&a.Kind, &a.ContentType, &sum, &a.Bytes, &up)
	if errors.Is(err, sql.ErrNoRows) {
		return Asset{}, ErrNotFound
	}
	if err != nil {
		return Asset{}, err
	}
	a.SHA256, a.Size, a.UpdatedAt = hex.EncodeToString(sum), len(a.Bytes), fromMs(up)
	return a, nil
}
