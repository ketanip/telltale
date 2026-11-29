package notifications

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/clock"
)

// ---- Slack (incoming webhook) ----

type slackAdapter struct{ http *http.Client }

func (a *slackAdapter) Kind() string { return KindSlack }

func (a *slackAdapter) Schema() Schema {
	return Schema{Kind: KindSlack, Label: "Slack", Description: "Posts to a Slack channel through an incoming webhook.",
		Fields: []SchemaField{{Key: "webhook_url", Label: "Webhook URL", Type: FieldURL, Required: true, Secret: true, MaxLength: 500,
			Help:        "Slack app > Incoming Webhooks > Add New Webhook to Workspace. The URL is the credential, so it is stored encrypted and never shown again.",
			Placeholder: "https://hooks.slack.com/services/…"}}}
}

func (a *slackAdapter) Validate(s Settings) error {
	if err := checkRequired(a.Schema(), s); err != nil {
		return err
	}
	if !strings.HasPrefix(s["webhook_url"], "https://") {
		return errors.New("Webhook URL must use https")
	}
	return nil
}

func (a *slackAdapter) Send(ctx context.Context, s Settings, m Message) (Result, error) {
	body, err := renderSlack(m)
	if err != nil {
		return Result{}, Permanent(err)
	}
	return postJSON(ctx, a.http, s["webhook_url"], body, nil)
}

// ---- Webhook (HMAC-signed JSON) ----

// Webhook headers. The signature is HMAC-SHA-256 over "<timestamp>.<body>" with the channel's signing
// secret, hex encoded: "sha256=<hex>". Receivers check it, reject timestamps more than five minutes away
// (replay) and dedupe on the delivery id, which is the same on every retry (VerifyWebhook).
const (
	HeaderSignature = "X-Telltale-Signature"
	HeaderTimestamp = "X-Telltale-Timestamp"
	HeaderDelivery  = "X-Telltale-Delivery"
	HeaderEvent     = "X-Telltale-Event"
)

// WebhookTolerance is the timestamp window receivers should accept.
const WebhookTolerance = 5 * time.Minute

type webhookAdapter struct {
	http  *http.Client
	clock clock.Clock
}

func (a *webhookAdapter) Kind() string { return KindWebhook }

func (a *webhookAdapter) Schema() Schema {
	return Schema{Kind: KindWebhook, Label: "Webhook", Description: "POSTs a JSON body signed with HMAC-SHA-256 (" + HeaderSignature + ", " + HeaderTimestamp + ").",
		Fields: []SchemaField{
			{Key: "url", Label: "URL", Type: FieldURL, Required: true, MaxLength: 2000, Placeholder: "https://example.com/hooks/telltale",
				Help: "Receives POST requests with Content-Type application/json."},
			{Key: "signing_secret", Label: "Signing secret", Type: FieldText, Required: true, Secret: true, MaxLength: 256,
				Help: "At least 16 characters. Verify " + HeaderSignature + " = sha256=HMAC-SHA-256(secret, timestamp + \".\" + body), reject timestamps older than 5 minutes and dedupe on " + HeaderDelivery + "."},
		}}
}

func (a *webhookAdapter) Validate(s Settings) error {
	if err := checkRequired(a.Schema(), s); err != nil {
		return err
	}
	if len(s["signing_secret"]) < 16 {
		return errors.New("Signing secret must be at least 16 characters")
	}
	return nil
}

func (a *webhookAdapter) Send(ctx context.Context, s Settings, m Message) (Result, error) {
	body, err := renderWebhook(m)
	if err != nil {
		return Result{}, Permanent(err)
	}
	ts := strconv.FormatInt(a.clock.Now().Unix(), 10)
	h := http.Header{}
	h.Set(HeaderTimestamp, ts)
	h.Set(HeaderSignature, SignWebhook(s["signing_secret"], ts, body))
	h.Set(HeaderDelivery, strconv.FormatInt(m.DeliveryID, 10))
	h.Set(HeaderEvent, sanitizeHeader(m.Event))
	return postJSON(ctx, a.http, s["url"], body, h)
}

// SignWebhook returns the signature header value for body sent at timestamp ts (Unix seconds as text).
func SignWebhook(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhook checks a received webhook as a receiver should: the signature (constant time) and that the
// timestamp is within tolerance of now. Deduping on the delivery id is the receiver's job.
func VerifyWebhook(secret, ts, signature string, body []byte, now time.Time, tolerance time.Duration) error {
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("bad timestamp")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return errors.New("timestamp outside tolerance (replay?)")
	}
	if !hmac.Equal([]byte(SignWebhook(secret, ts, body)), []byte(signature)) {
		return errors.New("signature mismatch")
	}
	return nil
}

// ---- Telegram (Bot API) ----

type telegramAdapter struct {
	http *http.Client
	base string
}

func (a *telegramAdapter) Kind() string { return KindTelegram }

func (a *telegramAdapter) Schema() Schema {
	return Schema{Kind: KindTelegram, Label: "Telegram", Description: "Sends a message through a Telegram bot.",
		Fields: []SchemaField{
			{Key: "bot_token", Label: "Bot token", Type: FieldText, Required: true, Secret: true, MaxLength: 100,
				Help: "From @BotFather (/newbot). Add the bot to the chat first.", Placeholder: "123456:ABC-…"},
			{Key: "chat_id", Label: "Chat ID", Type: FieldText, Required: true, MaxLength: 64,
				Help: "Numeric chat id (groups start with -100) or @channelusername.", Placeholder: "-1001234567890"},
		}}
}

func (a *telegramAdapter) Validate(s Settings) error {
	if err := checkRequired(a.Schema(), s); err != nil {
		return err
	}
	if strings.ContainsAny(s["bot_token"], "/?#% ") {
		return errors.New("Bot token has characters a token never has")
	}
	return nil
}

func (a *telegramAdapter) Send(ctx context.Context, s Settings, m Message) (Result, error) {
	body, err := json.Marshal(map[string]any{
		"chat_id": s["chat_id"], "text": renderTelegram(m), "parse_mode": "MarkdownV2",
		"link_preview_options": map[string]any{"is_disabled": true},
	})
	if err != nil {
		return Result{}, Permanent(err)
	}
	res, err := postJSON(ctx, a.http, a.base+"/bot"+s["bot_token"]+"/sendMessage", body, nil)
	if err != nil {
		// The Bot API path holds the token; make sure it never reaches the delivery log.
		err = scrubErr(err, s["bot_token"])
	}
	return res, err
}

// scrubErr replaces secret in err's text, keeping whether it is permanent.
func scrubErr(err error, secret string) error {
	if secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	e := fmt.Errorf("%s", strings.ReplaceAll(err.Error(), secret, "[secret]"))
	var p *PermanentError
	if errors.As(err, &p) {
		return Permanent(e)
	}
	return e
}
