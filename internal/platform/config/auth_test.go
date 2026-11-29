package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuthDefaultsModeNone(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Auth
	if a.MinPasswordLength != 10 || a.IdleTimeout != 24*time.Hour || a.SessionLifetime != 30*24*time.Hour ||
		a.TwoFactorRequired() || a.MaxFailedSignIns != 5 || a.MaxFailedSignInsPerIP != 20 ||
		a.LockoutDuration != 15*time.Minute {
		t.Fatalf("auth defaults = %+v", a)
	}
	if got := cfg.AuthSecretKeyPath(); got != filepath.Join("data", "secret.key") {
		t.Fatalf("secret key path = %q", got)
	}
}

func TestAuthDefaultsFollowMode(t *testing.T) {
	cases := map[string]struct {
		min       int
		idle, abs time.Duration
		twoFA     bool
	}{
		ModeGDPR:   {12, 60 * time.Minute, 7 * 24 * time.Hour, false},
		ModeHIPAA:  {12, 15 * time.Minute, 12 * time.Hour, true},
		ModeStrict: {14, 15 * time.Minute, 8 * time.Hour, true},
	}
	for mode, w := range cases {
		t.Run(mode, func(t *testing.T) {
			cfg, err := Parse([]byte("url: http://localhost:7419\ncompliance: {mode: " + mode + "}\n"))
			if err != nil {
				t.Fatal(err)
			}
			a := cfg.Auth
			if a.MinPasswordLength != w.min || a.IdleTimeout != w.idle || a.SessionLifetime != w.abs || a.TwoFactorRequired() != w.twoFA {
				t.Fatalf("auth = %+v", a)
			}
			if len(cfg.Compliance.Customised) != 0 {
				t.Fatalf("Customised = %v", cfg.Compliance.Customised)
			}
		})
	}
}

func TestAuthOverridesAreCustomised(t *testing.T) {
	cfg, err := Parse([]byte(`url: http://localhost:7419
compliance: {mode: hipaa}
auth:
  min_password_length: 16
  idle_timeout: 30m
  require_2fa: false
`))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(cfg.Compliance.Customised, "\n")
	for _, w := range []string{
		"auth.min_password_length: 16 (mode default 12)",
		"auth.idle_timeout: 30m0s (mode default 15m0s)",
		"auth.require_2fa: false (mode default true)",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("Customised %q missing %q", got, w)
		}
	}
	if strings.Contains(got, "session_lifetime") {
		t.Errorf("session_lifetime not overridden but listed: %q", got)
	}
}

func TestAuthValidation(t *testing.T) {
	_, err := Parse([]byte(`url: http://localhost:7419
auth:
  min_password_length: 4
  idle_timeout: 48h
  session_lifetime: 24h
  ip_allowlist: [10.0.0.0/8, 192.0.2.7, nonsense]
`))
	if err == nil {
		t.Fatal("want errors")
	}
	for _, w := range []string{"auth.min_password_length 4", "must not be longer than auth.session_lifetime", `auth.ip_allowlist[2]: "nonsense"`} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("err %q missing %q", err, w)
		}
	}
}

func TestAuthIPAllowlistAndKeyPath(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\nauth: {ip_allowlist: [10.1.2.3/8, 192.0.2.7, '2001:db8::/32'], secret_key_file: /etc/telltale/secret.key}\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Auth.ParsedIPAllowlist()
	if len(p) != 3 || p[0].String() != "10.0.0.0/8" || p[1].String() != "192.0.2.7/32" || p[2].String() != "2001:db8::/32" {
		t.Fatalf("allowlist = %v", p)
	}
	if cfg.AuthSecretKeyPath() != "/etc/telltale/secret.key" {
		t.Fatalf("key path = %q", cfg.AuthSecretKeyPath())
	}
	cfg.path = "/srv/telltale/telltale.yml"
	cfg.Auth.SecretKeyFile = "keys/secret.key"
	if cfg.AuthSecretKeyPath() != "/srv/telltale/keys/secret.key" {
		t.Fatalf("relative key path = %q", cfg.AuthSecretKeyPath())
	}
}
