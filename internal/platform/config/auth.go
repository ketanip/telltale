package config

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"time"
)

// Auth holds the `auth:` section: sign-in, sessions, password policy, 2FA and the UI/API IP allowlist (D24,
// D26, D29). Every key is optional. In compliance modes gdpr/hipaa/strict the mode supplies the defaults of
// min_password_length, idle_timeout, session_lifetime and require_2fa (ComplianceFloors); a value written here
// overrides the mode's default and is listed in Compliance.Customised (D29: never silent).
type Auth struct {
	// SecretKeyFile is the 32-byte key (64 hex characters) that encrypts TOTP secrets at rest and keys the
	// recovery-code hashes. Empty means data_dir/secret.key. A relative path is relative to telltale.yml.
	// Telltale creates the file (mode 0600) on first start when it is missing. Back it up together with the
	// database: without it, every user's 2FA must be reset.
	SecretKeyFile string `yaml:"secret_key_file"`

	// MinPasswordLength is the shortest password accepted, in characters. Default 10 (mode none) or the
	// mode's value.
	MinPasswordLength int `yaml:"min_password_length"`
	// IdleTimeout signs a session out after this long without a request.
	IdleTimeout time.Duration `yaml:"idle_timeout"`
	// SessionLifetime is the absolute lifetime of a session, however active.
	SessionLifetime time.Duration `yaml:"session_lifetime"`
	// Require2FA makes every user set up TOTP before using Telltale. The organisation setting can also turn
	// it on; either one is enough. Default false (mode none) or the mode's value.
	Require2FA *bool `yaml:"require_2fa"`

	// MaxFailedSignIns failed attempts for one username lock that username for LockoutDuration.
	MaxFailedSignIns int `yaml:"max_failed_sign_ins"`
	// MaxFailedSignInsPerIP failed attempts from one IP address lock that address for LockoutDuration.
	MaxFailedSignInsPerIP int `yaml:"max_failed_sign_ins_per_ip"`
	// LockoutDuration is both the counting window for failures and how long a lock lasts.
	LockoutDuration time.Duration `yaml:"lockout_duration"`

	// IPAllowlist limits the UI and the management API (never ingest) to these CIDRs or addresses. Empty
	// allows every address.
	IPAllowlist []string `yaml:"ip_allowlist"`
}

// Auth defaults in compliance mode none.
const (
	DefaultMinPasswordLength     = 10
	DefaultIdleTimeout           = 24 * time.Hour
	DefaultSessionLifetime       = 30 * 24 * time.Hour
	DefaultMaxFailedSignIns      = 5
	DefaultMaxFailedSignInsPerIP = 20
	DefaultLockoutDuration       = 15 * time.Minute
	DefaultSecretKeyFileName     = "secret.key"
)

// authDefaults returns the defaults of mode: the mode's floor values where it has them, otherwise mode none's.
func authDefaults(mode string) Auth {
	mf, ok := ComplianceFloors(mode)
	if !ok {
		mf, _ = ComplianceFloors(ModeNone)
	}
	req := mf.TwoFactorRequired
	a := Auth{
		MinPasswordLength:     DefaultMinPasswordLength,
		IdleTimeout:           DefaultIdleTimeout,
		SessionLifetime:       DefaultSessionLifetime,
		Require2FA:            &req,
		MaxFailedSignIns:      DefaultMaxFailedSignIns,
		MaxFailedSignInsPerIP: DefaultMaxFailedSignInsPerIP,
		LockoutDuration:       DefaultLockoutDuration,
	}
	if mf.MinPasswordLength > 0 {
		a.MinPasswordLength = mf.MinPasswordLength
	}
	if mf.MaxIdleSignOut > 0 {
		a.IdleTimeout = mf.MaxIdleSignOut
	}
	if mf.MaxSessionLifetime > 0 {
		a.SessionLifetime = mf.MaxSessionLifetime
	}
	return a
}

func (a *Auth) applyDefaults(mode string) {
	d := authDefaults(mode)
	if a.MinPasswordLength == 0 {
		a.MinPasswordLength = d.MinPasswordLength
	}
	if a.IdleTimeout == 0 {
		a.IdleTimeout = d.IdleTimeout
	}
	if a.SessionLifetime == 0 {
		a.SessionLifetime = d.SessionLifetime
	}
	if a.Require2FA == nil {
		a.Require2FA = d.Require2FA
	}
	if a.MaxFailedSignIns == 0 {
		a.MaxFailedSignIns = d.MaxFailedSignIns
	}
	if a.MaxFailedSignInsPerIP == 0 {
		a.MaxFailedSignInsPerIP = d.MaxFailedSignInsPerIP
	}
	if a.LockoutDuration == 0 {
		a.LockoutDuration = d.LockoutDuration
	}
	a.SecretKeyFile = strings.TrimSpace(a.SecretKeyFile)
}

// TwoFactorRequired reports whether auth.require_2fa is on.
func (a Auth) TwoFactorRequired() bool { return a.Require2FA != nil && *a.Require2FA }

// ParsedIPAllowlist returns auth.ip_allowlist as prefixes (a single address becomes a /32 or /128). Validate
// has already rejected bad entries, so errors cannot happen on a loaded config.
func (a Auth) ParsedIPAllowlist() []netip.Prefix {
	out, _ := parseCIDRs(a.IPAllowlist)
	return out
}

func parseCIDRs(list []string) ([]netip.Prefix, []error) {
	var out []netip.Prefix
	var errs []error
	for i, s := range list {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		if ip, err := netip.ParseAddr(s); err == nil {
			ip = ip.Unmap()
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
			continue
		}
		errs = append(errs, fmt.Errorf("auth.ip_allowlist[%d]: %q is not a CIDR or IP address", i, s))
	}
	return out, errs
}

func (a *Auth) validate() []error {
	var errs []error
	if a.MinPasswordLength < 8 || a.MinPasswordLength > 128 {
		errs = append(errs, fmt.Errorf("auth.min_password_length %d must be between 8 and 128", a.MinPasswordLength))
	}
	if a.IdleTimeout < time.Minute || a.IdleTimeout > 30*24*time.Hour {
		errs = append(errs, fmt.Errorf("auth.idle_timeout %s must be between 1m and 720h", a.IdleTimeout))
	}
	if a.SessionLifetime < 5*time.Minute || a.SessionLifetime > 365*24*time.Hour {
		errs = append(errs, fmt.Errorf("auth.session_lifetime %s must be between 5m and 8760h", a.SessionLifetime))
	}
	if a.IdleTimeout > a.SessionLifetime {
		errs = append(errs, fmt.Errorf("auth.idle_timeout %s must not be longer than auth.session_lifetime %s", a.IdleTimeout, a.SessionLifetime))
	}
	if a.MaxFailedSignIns < 1 || a.MaxFailedSignIns > 1000 {
		errs = append(errs, fmt.Errorf("auth.max_failed_sign_ins %d must be between 1 and 1000", a.MaxFailedSignIns))
	}
	if a.MaxFailedSignInsPerIP < 1 || a.MaxFailedSignInsPerIP > 100000 {
		errs = append(errs, fmt.Errorf("auth.max_failed_sign_ins_per_ip %d must be between 1 and 100000", a.MaxFailedSignInsPerIP))
	}
	if a.LockoutDuration < time.Second || a.LockoutDuration > 24*time.Hour {
		errs = append(errs, fmt.Errorf("auth.lockout_duration %s must be between 1s and 24h", a.LockoutDuration))
	}
	_, cidrErrs := parseCIDRs(a.IPAllowlist)
	errs = append(errs, cidrErrs...)
	return errs
}

// noteAuthCustomised appends to Compliance.Customised every auth value that differs from the mode's default
// (D29). Called after validateCompliance, which resets the list.
func (c *Config) noteAuthCustomised() {
	mode := c.Compliance.Mode
	if mode == ModeNone {
		return
	}
	if _, ok := ComplianceFloors(mode); !ok {
		return
	}
	d := authDefaults(mode)
	a := c.Auth
	note := func(format string, v ...any) {
		c.Compliance.Customised = append(c.Compliance.Customised, fmt.Sprintf(format, v...))
	}
	if a.MinPasswordLength != d.MinPasswordLength {
		note("auth.min_password_length: %d (mode default %d)", a.MinPasswordLength, d.MinPasswordLength)
	}
	if a.IdleTimeout != d.IdleTimeout {
		note("auth.idle_timeout: %s (mode default %s)", a.IdleTimeout, d.IdleTimeout)
	}
	if a.SessionLifetime != d.SessionLifetime {
		note("auth.session_lifetime: %s (mode default %s)", a.SessionLifetime, d.SessionLifetime)
	}
	if a.TwoFactorRequired() != *d.Require2FA {
		note("auth.require_2fa: %t (mode default %t)", a.TwoFactorRequired(), *d.Require2FA)
	}
}

// AuthSecretKeyPath is the resolved auth.secret_key_file: data_dir/secret.key when empty, relative paths
// taken from the folder of telltale.yml (or as given when the config was built with Parse).
func (c *Config) AuthSecretKeyPath() string {
	p := c.Auth.SecretKeyFile
	switch {
	case p == "":
		return filepath.Join(c.DataDir, DefaultSecretKeyFileName)
	case filepath.IsAbs(p) || c.path == "":
		return p
	default:
		return filepath.Join(filepath.Dir(c.path), p)
	}
}
