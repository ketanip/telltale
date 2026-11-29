package config

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Notifications holds the `notifications:` section (D13, D15, D25): the SMTP server e-mail is sent through,
// delivery retries, the Telegram Bot API address and the weekly digest schedule. Every key is optional; with no
// smtp.host, e-mail channels and personal e-mails are off (other channels still work).
type Notifications struct {
	SMTP SMTP `yaml:"smtp"`
	// TelegramAPIURL is the Bot API base URL. Default https://api.telegram.org.
	TelegramAPIURL string `yaml:"telegram_api_url"`
	// AllowPrivateTargets lets Slack, webhook and Telegram channels reach loopback, private and link-local
	// addresses. Default false: channel URLs are typed in the UI, and reaching the server's own network from
	// there would be server-side request forgery.
	AllowPrivateTargets bool `yaml:"allow_private_targets"`
	// SendTimeout bounds one delivery attempt.
	SendTimeout time.Duration `yaml:"send_timeout"`
	// MaxAttempts is how often a delivery is tried before it is marked failed (backoff 30s, 2m, 10m, 30m, 1h…).
	MaxAttempts int `yaml:"max_attempts"`
	// DeliveryLogRetention is how long delivery log rows are kept.
	DeliveryLogRetention time.Duration `yaml:"delivery_log_retention"`
	Digest               Digest        `yaml:"digest"`
}

// SMTP is the outgoing mail server.
type SMTP struct {
	Host string `yaml:"host"`
	// Port defaults to 587 (starttls), 465 (tls) or 25 (none).
	Port int `yaml:"port"`
	// Security: starttls (default; refuses servers without STARTTLS), tls (implicit TLS, port 465) or none
	// (plain; only for a relay on localhost).
	Security string `yaml:"security"`
	Username string `yaml:"username"`
	// Password, or PasswordFile (first line of the file; relative to telltale.yml). At most one of them.
	Password     string `yaml:"password"`
	PasswordFile string `yaml:"password_file"`
	// From is the sender, e.g. "Telltale <telltale@example.com>". Required when host is set.
	From    string        `yaml:"from"`
	Timeout time.Duration `yaml:"timeout"`
}

// Digest is the weekly digest schedule, in the organisation's timezone.
type Digest struct {
	Enabled *bool  `yaml:"enabled"`
	Weekday string `yaml:"weekday"` // monday … sunday
	Hour    int    `yaml:"hour"`    // 0-23
}

// SMTP security modes.
const (
	SMTPStartTLS = "starttls"
	SMTPTLS      = "tls"
	SMTPNone     = "none"
)

// Notification defaults.
const (
	DefaultTelegramAPIURL       = "https://api.telegram.org"
	DefaultSendTimeout          = 10 * time.Second
	DefaultMaxAttempts          = 6
	DefaultDeliveryLogRetention = 30 * 24 * time.Hour
	DefaultSMTPTimeout          = 10 * time.Second
	DefaultDigestWeekday        = "monday"
	DefaultDigestHour           = 9
)

var weekdays = map[string]time.Weekday{
	"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday,
	"thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday,
}

func (n *Notifications) applyDefaults() {
	if n.TelegramAPIURL == "" {
		n.TelegramAPIURL = DefaultTelegramAPIURL
	}
	n.TelegramAPIURL = strings.TrimRight(n.TelegramAPIURL, "/")
	if n.SendTimeout == 0 {
		n.SendTimeout = DefaultSendTimeout
	}
	if n.MaxAttempts == 0 {
		n.MaxAttempts = DefaultMaxAttempts
	}
	if n.DeliveryLogRetention == 0 {
		n.DeliveryLogRetention = DefaultDeliveryLogRetention
	}
	s := &n.SMTP
	if s.Security == "" {
		s.Security = SMTPStartTLS
	}
	if s.Port == 0 {
		switch s.Security {
		case SMTPTLS:
			s.Port = 465
		case SMTPNone:
			s.Port = 25
		default:
			s.Port = 587
		}
	}
	if s.Timeout == 0 {
		s.Timeout = DefaultSMTPTimeout
	}
	if n.Digest.Enabled == nil {
		on := true
		n.Digest.Enabled = &on
	}
	if n.Digest.Weekday == "" {
		n.Digest.Weekday = DefaultDigestWeekday
	}
	n.Digest.Weekday = strings.ToLower(n.Digest.Weekday)
}

// defaultNotifications holds the defaults that have a meaningful zero (digest hour 0 = midnight); Parse sets
// them before decoding so a value written in the file wins.
func defaultNotifications() Notifications {
	return Notifications{Digest: Digest{Hour: DefaultDigestHour}}
}

func (n Notifications) validate() []error {
	var errs []error
	if u, err := url.Parse(n.TelegramAPIURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		errs = append(errs, fmt.Errorf("notifications.telegram_api_url %q must be an absolute http(s) URL", n.TelegramAPIURL))
	}
	if n.SendTimeout < time.Second || n.SendTimeout > 5*time.Minute {
		errs = append(errs, fmt.Errorf("notifications.send_timeout %s must be between 1s and 5m", n.SendTimeout))
	}
	if n.MaxAttempts < 1 || n.MaxAttempts > 20 {
		errs = append(errs, fmt.Errorf("notifications.max_attempts %d must be between 1 and 20", n.MaxAttempts))
	}
	if n.DeliveryLogRetention < 24*time.Hour {
		errs = append(errs, fmt.Errorf("notifications.delivery_log_retention %s must be at least 24h", n.DeliveryLogRetention))
	}
	if _, ok := weekdays[n.Digest.Weekday]; !ok {
		errs = append(errs, fmt.Errorf("notifications.digest.weekday %q must be a day name (monday … sunday)", n.Digest.Weekday))
	}
	if n.Digest.Hour < 0 || n.Digest.Hour > 23 {
		errs = append(errs, fmt.Errorf("notifications.digest.hour %d must be between 0 and 23", n.Digest.Hour))
	}
	s := n.SMTP
	switch s.Security {
	case SMTPStartTLS, SMTPTLS, SMTPNone:
	default:
		errs = append(errs, fmt.Errorf("notifications.smtp.security %q must be one of: starttls, tls, none", s.Security))
	}
	if s.Port < 1 || s.Port > 65535 {
		errs = append(errs, fmt.Errorf("notifications.smtp.port %d must be between 1 and 65535", s.Port))
	}
	if s.Timeout < time.Second || s.Timeout > 5*time.Minute {
		errs = append(errs, fmt.Errorf("notifications.smtp.timeout %s must be between 1s and 5m", s.Timeout))
	}
	if s.Password != "" && s.PasswordFile != "" {
		errs = append(errs, errors.New("notifications.smtp: set password or password_file, not both"))
	}
	if s.Host != "" {
		if s.From == "" {
			errs = append(errs, errors.New("notifications.smtp.from is required when notifications.smtp.host is set"))
		} else if _, err := mail.ParseAddress(s.From); err != nil {
			errs = append(errs, fmt.Errorf("notifications.smtp.from %q is not an e-mail address: %v", s.From, err))
		}
	} else if s.Username != "" || s.Password != "" || s.PasswordFile != "" || s.From != "" {
		errs = append(errs, errors.New("notifications.smtp.host is required when other smtp keys are set"))
	}
	return errs
}

// EmailEnabled reports whether an SMTP server is configured.
func (n Notifications) EmailEnabled() bool { return n.SMTP.Host != "" }

// DigestEnabled reports whether the weekly digest is sent.
func (n Notifications) DigestEnabled() bool { return n.Digest.Enabled == nil || *n.Digest.Enabled }

// DigestWeekday is the digest day as a time.Weekday.
func (n Notifications) DigestWeekday() time.Weekday { return weekdays[n.Digest.Weekday] }

// SMTPPassword returns the SMTP password: smtp.password, or the first line of smtp.password_file (relative to
// telltale.yml).
func (c *Config) SMTPPassword() (string, error) {
	s := c.Notifications.SMTP
	if s.PasswordFile == "" {
		return s.Password, nil
	}
	p := s.PasswordFile
	if !filepath.IsAbs(p) && c.path != "" {
		p = filepath.Join(filepath.Dir(c.path), p)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("read notifications.smtp.password_file: %w", err)
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	return strings.TrimSpace(line), nil
}
