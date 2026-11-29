package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNotificationsDefaults(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.Notifications
	if n.EmailEnabled() || n.TelegramAPIURL != DefaultTelegramAPIURL || n.SendTimeout != 10*time.Second ||
		n.MaxAttempts != 6 || n.DeliveryLogRetention != 30*24*time.Hour || n.AllowPrivateTargets {
		t.Fatalf("defaults = %+v", n)
	}
	if n.SMTP.Security != SMTPStartTLS || n.SMTP.Port != 587 || n.SMTP.Timeout != 10*time.Second {
		t.Fatalf("smtp defaults = %+v", n.SMTP)
	}
	if !n.DigestEnabled() || n.DigestWeekday() != time.Monday || n.Digest.Hour != 9 {
		t.Fatalf("digest defaults = %+v", n.Digest)
	}
}

func TestNotificationsValues(t *testing.T) {
	cfg, err := Parse([]byte(`url: http://localhost:7419
notifications:
  smtp:
    host: mail.example.test
    security: tls
    username: telltale
    password: made-up-password
    from: "Telltale <telltale@example.test>"
  telegram_api_url: http://127.0.0.1:9999/
  digest: {weekday: Friday, hour: 0}
`))
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.Notifications
	if !n.EmailEnabled() || n.SMTP.Port != 465 || n.TelegramAPIURL != "http://127.0.0.1:9999" {
		t.Fatalf("values = %+v", n)
	}
	if n.DigestWeekday() != time.Friday || n.Digest.Hour != 0 {
		t.Fatalf("digest = %+v", n.Digest)
	}
	if p, err := cfg.SMTPPassword(); err != nil || p != "made-up-password" {
		t.Fatalf("password = %q, %v", p, err)
	}
}

func TestNotificationsInvalid(t *testing.T) {
	cases := map[string]string{
		"security":   "notifications: {smtp: {host: h, from: a@example.test, security: ssl}}",
		"from":       "notifications: {smtp: {host: h}}",
		"no host":    "notifications: {smtp: {username: u}}",
		"both pw":    "notifications: {smtp: {host: h, from: a@example.test, password: x, password_file: f}}",
		"weekday":    "notifications: {digest: {weekday: someday}}",
		"hour":       "notifications: {digest: {hour: 24}}",
		"attempts":   "notifications: {max_attempts: 50}",
		"telegram":   "notifications: {telegram_api_url: not-a-url}",
		"retention":  "notifications: {delivery_log_retention: 1h}",
		"unknownkey": "notifications: {smpt: {}}",
	}
	for name, y := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte("url: http://localhost:7419\n" + y + "\n")); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestSMTPPasswordFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "smtp.pw"), []byte(" made-up \nignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	y := "url: http://localhost:7419\nnotifications: {smtp: {host: h, from: a@example.test, password_file: smtp.pw}}\n"
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := cfg.SMTPPassword()
	if err != nil || p != "made-up" {
		t.Fatalf("password = %q, %v", p, err)
	}
	if !strings.HasSuffix(cfg.Path(), FileName) {
		t.Fatal(cfg.Path())
	}
}
