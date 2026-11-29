package notifications

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/registry"
)

// Adapter is the Channel port: one delivery mechanism (email, slack, webhook, telegram). An adapter is built
// once from Env and is stateless across channels: every Send gets the channel's decrypted settings.
type Adapter interface {
	// Kind is the registry name, stored in notification_channels.kind.
	Kind() string
	// Schema describes the channel settings, so the UI renders the form without knowing the adapter.
	Schema() Schema
	// Validate checks complete settings (after secrets kept from earlier saves are merged in).
	Validate(s Settings) error
	// Send delivers m. Result.Code is the remote status (HTTP status or SMTP reply code) when there is one.
	// A Permanent error is not retried.
	Send(ctx context.Context, s Settings, m Message) (Result, error)
}

// Settings are a channel's settings by field key, secrets decrypted.
type Settings map[string]string

// Result is the outcome of one attempt.
type Result struct {
	Code int // HTTP status or SMTP reply code; 0 = none
}

// PermanentError marks a failure that a retry cannot fix (bad address, 4xx other than 408/429).
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent wraps err as a PermanentError.
func Permanent(err error) error { return &PermanentError{Err: err} }

// FieldType is the input type of a settings field.
type FieldType string

// Field types the UI knows.
const (
	FieldText   FieldType = "text"
	FieldURL    FieldType = "url"
	FieldEmails FieldType = "emails" // comma-separated e-mail addresses
)

// SchemaField is one field of a channel form.
type SchemaField struct {
	Key         string    `json:"key"`
	Label       string    `json:"label"`
	Type        FieldType `json:"type"`
	Required    bool      `json:"required"`
	Secret      bool      `json:"secret"` // encrypted at rest, write-only: the API reports only that it is set
	Help        string    `json:"help,omitempty"`
	Placeholder string    `json:"placeholder,omitempty"`
	MaxLength   int       `json:"max_length"`
}

// Schema describes an adapter's settings form.
type Schema struct {
	Kind        string        `json:"kind"`
	Label       string        `json:"label"`
	Description string        `json:"description"`
	Fields      []SchemaField `json:"fields"`
}

// Field returns the field with key k.
func (s Schema) Field(k string) (SchemaField, bool) {
	for _, f := range s.Fields {
		if f.Key == k {
			return f, true
		}
	}
	return SchemaField{}, false
}

// checkRequired validates presence, length and type of every field of sc in s.
func checkRequired(sc Schema, s Settings) error {
	for k := range s {
		if _, ok := sc.Field(k); !ok {
			return fmt.Errorf("unknown field %q", k)
		}
	}
	for _, f := range sc.Fields {
		v := s[f.Key]
		if v == "" {
			if f.Required {
				return fmt.Errorf("%s is required", f.Label)
			}
			continue
		}
		if f.MaxLength > 0 && len(v) > f.MaxLength {
			return fmt.Errorf("%s is longer than %d characters", f.Label, f.MaxLength)
		}
		switch f.Type {
		case FieldURL:
			u, err := url.Parse(v)
			if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
				return fmt.Errorf("%s must be an absolute http(s) URL", f.Label)
			}
		case FieldEmails:
			if _, err := parseAddressList(v); err != nil {
				return fmt.Errorf("%s: %v", f.Label, err)
			}
		}
	}
	return nil
}

func parseAddressList(v string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		a, err := mail.ParseAddress(p)
		if err != nil {
			return nil, fmt.Errorf("%q is not an e-mail address", p)
		}
		out = append(out, a.Address)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no e-mail address")
	}
	if len(out) > 50 {
		return nil, fmt.Errorf("at most 50 addresses")
	}
	return out, nil
}

// Env is what adapter factories get: shared clients and the telltale.yml notifications section.
type Env struct {
	Config config.Notifications
	// SMTPPassword is config.SMTPPassword(), read once at startup.
	SMTPPassword string
	// HTTP is used by the HTTP adapters. nil = NewHTTPClient(Config).
	HTTP *http.Client
	// TLS overrides the SMTP TLS settings (tests: a private root CA). nil = system roots, TLS 1.2+.
	TLS   *tls.Config
	Clock clock.Clock
	Log   *slog.Logger
}

func (e Env) clock() clock.Clock {
	if e.Clock == nil {
		return clock.System{}
	}
	return e.Clock
}

func (e Env) httpClient() *http.Client {
	if e.HTTP != nil {
		return e.HTTP
	}
	return NewHTTPClient(e.Config.AllowPrivateTargets, e.Config.SendTimeout)
}

// Adapters is the channel registry. The four v1 adapters register themselves in this package's init; the
// composition root opens every name in Adapters.Names() with one Env.
var Adapters = registry.New[Adapter, Env]("notification channel")

// Kinds of the built-in adapters.
const (
	KindEmail    = "email"
	KindSlack    = "slack"
	KindWebhook  = "webhook"
	KindTelegram = "telegram"
)

func init() {
	Adapters.Register(KindEmail, func(e Env) (Adapter, error) { return newEmail(e), nil })
	Adapters.Register(KindSlack, func(e Env) (Adapter, error) { return &slackAdapter{http: e.httpClient()}, nil })
	Adapters.Register(KindWebhook, func(e Env) (Adapter, error) {
		return &webhookAdapter{http: e.httpClient(), clock: e.clock()}, nil
	})
	Adapters.Register(KindTelegram, func(e Env) (Adapter, error) {
		return &telegramAdapter{http: e.httpClient(), base: e.Config.TelegramAPIURL}, nil
	})
}

// OpenAll opens every registered adapter with env.
func OpenAll(env Env) (map[string]Adapter, error) {
	out := map[string]Adapter{}
	for _, n := range Adapters.Names() {
		a, err := Adapters.Open(n, env)
		if err != nil {
			return nil, err
		}
		out[n] = a
	}
	return out, nil
}

// backoff is the wait before attempt n+1 after n failed attempts (n ≥ 1).
func backoff(n int) time.Duration {
	steps := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}
	if n-1 < len(steps) {
		return steps[n-1]
	}
	return 2 * time.Hour
}
