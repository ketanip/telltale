package notifications

import (
	"encoding/json"
	"fmt"
	htmltemplate "html/template"
	"strings"
	texttemplate "text/template"
	"time"
)

// Templates: plain text + HTML e-mail, Slack Block Kit, Telegram MarkdownV2 and the webhook JSON body. All are
// branded (D25): app name, logo and footer.

// levelColour is the accent of a level (Slack attachments colour, e-mail bar).
func levelColour(level string) string {
	switch level {
	case "fatal":
		return "#7f1d1d"
	case "error":
		return "#dc2626"
	case "warning":
		return "#d97706"
	case "info":
		return "#2563eb"
	default:
		return "#6b7280"
	}
}

type emailView struct {
	Message
	Colour string
}

const emailText = `{{.Title}}
{{if .Headline}}
{{.Headline}}
{{end}}{{if .Text}}
{{.Text}}
{{end}}{{range .Fields}}
{{.Name}}: {{.Value}}{{end}}
{{with .Digest}}
{{.NewIssues}} new issues, {{.Regressions}} regressions, {{.Events}} events ({{.From.Format "2 Jan"}} – {{.To.Format "2 Jan 2006"}}, {{.Timezone}})
{{if .Top}}
Top issues:{{range .Top}}
  {{.ShortID}}  {{.Title}} ({{.Events}} events)
  {{.URL}}{{end}}
{{end}}{{if .New}}
New issues:{{range .New}}
  {{.ShortID}}  {{.Title}}
  {{.URL}}{{end}}
{{end}}{{if .Regressed}}
Regressions:{{range .Regressed}}
  {{.ShortID}}  {{.Title}}
  {{.URL}}{{end}}
{{end}}{{if .AssignedNum}}
Assigned to you and unresolved: {{.AssignedNum}}{{range .Assigned}}
  {{.ShortID}}  {{.Title}}
  {{.URL}}{{end}}
{{end}}{{end}}{{if .URL}}
Open: {{.URL}}
{{end}}
--
{{.Brand.Footer}}
Notification settings: {{.Brand.SettingsURL}}
`

const emailHTML = `<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>{{.Title}}</title></head>
<body style="margin:0;padding:24px;background:#f4f4f5;font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;color:#18181b">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:600px;margin:0 auto;background:#ffffff;border-radius:8px;overflow:hidden">
<tr><td style="padding:16px 24px;border-bottom:1px solid #e4e4e7">{{if .Brand.LogoURL}}<img src="{{.Brand.LogoURL}}" alt="{{.Brand.AppName}}" height="28" style="height:28px;border:0">{{else}}<strong style="font-size:16px">{{.Brand.AppName}}</strong>{{end}}</td></tr>
<tr><td style="height:4px;background:{{.Colour}}"></td></tr>
<tr><td style="padding:24px">
<h1 style="margin:0 0 8px;font-size:18px">{{.Title}}</h1>
{{if .Headline}}<p style="margin:0 0 12px;font-family:ui-monospace,Menlo,Consolas,monospace;font-size:14px;word-break:break-word">{{.Headline}}</p>{{end}}
{{if .Text}}<p style="margin:0 0 12px;font-size:14px;line-height:1.5">{{.Text}}</p>{{end}}
{{if .Fields}}<table role="presentation" cellpadding="0" cellspacing="0" style="font-size:13px;margin:0 0 16px">{{range .Fields}}<tr><td style="padding:2px 16px 2px 0;color:#71717a">{{.Name}}</td><td style="padding:2px 0">{{.Value}}</td></tr>{{end}}</table>{{end}}
{{with .Digest}}<p style="font-size:14px;margin:0 0 16px"><strong>{{.NewIssues}}</strong> new issues · <strong>{{.Regressions}}</strong> regressions · <strong>{{.Events}}</strong> events<br><span style="color:#71717a">{{.From.Format "2 Jan"}} – {{.To.Format "2 Jan 2006"}} ({{.Timezone}})</span></p>
{{if .Top}}<h2 style="font-size:15px;margin:16px 0 8px">Top issues</h2>{{range .Top}}<p style="margin:0 0 6px;font-size:13px"><a href="{{.URL}}" style="color:#2563eb">{{.ShortID}}</a> {{.Title}} <span style="color:#71717a">· {{.Events}} events</span></p>{{end}}{{end}}
{{if .New}}<h2 style="font-size:15px;margin:16px 0 8px">New issues</h2>{{range .New}}<p style="margin:0 0 6px;font-size:13px"><a href="{{.URL}}" style="color:#2563eb">{{.ShortID}}</a> {{.Title}}</p>{{end}}{{end}}
{{if .Regressed}}<h2 style="font-size:15px;margin:16px 0 8px">Regressions</h2>{{range .Regressed}}<p style="margin:0 0 6px;font-size:13px"><a href="{{.URL}}" style="color:#2563eb">{{.ShortID}}</a> {{.Title}}</p>{{end}}{{end}}
{{if .AssignedNum}}<h2 style="font-size:15px;margin:16px 0 8px">Assigned to you ({{.AssignedNum}} unresolved)</h2>{{range .Assigned}}<p style="margin:0 0 6px;font-size:13px"><a href="{{.URL}}" style="color:#2563eb">{{.ShortID}}</a> {{.Title}}</p>{{end}}{{end}}
{{end}}
{{if .URL}}<p style="margin:16px 0 0"><a href="{{.URL}}" style="display:inline-block;padding:8px 14px;background:#18181b;color:#ffffff;border-radius:6px;text-decoration:none;font-size:14px">Open in {{.Brand.AppName}}</a></p>{{end}}
</td></tr>
<tr><td style="padding:16px 24px;border-top:1px solid #e4e4e7;font-size:12px;color:#71717a">{{.Brand.Footer}} · <a href="{{.Brand.SettingsURL}}" style="color:#71717a">Notification settings</a></td></tr>
</table></body></html>
`

var (
	emailTextTmpl = texttemplate.Must(texttemplate.New("text").Parse(emailText))
	emailHTMLTmpl = htmltemplate.Must(htmltemplate.New("html").Parse(emailHTML))
)

// renderEmail returns the subject, text and HTML bodies.
func renderEmail(m Message) (subject, text, html string, err error) {
	subject = "[" + m.Brand.AppName + "] " + m.Title
	if m.Headline != "" {
		subject += ": " + m.Headline
	}
	subject = truncate(oneLineAll(subject), 200)
	v := emailView{Message: m, Colour: levelColour(m.Level)}
	var tb, hb strings.Builder
	if err := emailTextTmpl.Execute(&tb, v); err != nil {
		return "", "", "", err
	}
	if err := emailHTMLTmpl.Execute(&hb, v); err != nil {
		return "", "", "", err
	}
	return subject, tb.String(), hb.String(), nil
}

// slackEscape escapes the three characters Slack mrkdwn reserves.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// renderSlack returns the incoming-webhook body: Block Kit blocks plus a text fallback for notifications.
func renderSlack(m Message) ([]byte, error) {
	fallback := m.Title
	if m.Headline != "" {
		fallback += ": " + m.Headline
	}
	head := "*" + slackEscape(m.Title) + "*"
	if m.Headline != "" {
		if m.URL != "" {
			head += "\n<" + m.URL + "|" + slackEscape(truncate(m.Headline, 300)) + ">"
		} else {
			head += "\n" + slackEscape(truncate(m.Headline, 300))
		}
	}
	if m.Text != "" {
		head += "\n" + slackEscape(truncate(m.Text, 2000))
	}
	blocks := []map[string]any{{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": head}}}
	if len(m.Fields) > 0 {
		var fs []map[string]any
		for i, f := range m.Fields {
			if i == 10 { // Slack allows 10 fields per section
				break
			}
			fs = append(fs, map[string]any{"type": "mrkdwn", "text": "*" + slackEscape(f.Name) + "*\n" + slackEscape(truncate(f.Value, 500))})
		}
		blocks = append(blocks, map[string]any{"type": "section", "fields": fs})
	}
	if d := m.Digest; d != nil {
		var b strings.Builder
		fmt.Fprintf(&b, "*%d* new issues · *%d* regressions · *%d* events", d.NewIssues, d.Regressions, d.Events)
		for _, it := range d.Top {
			fmt.Fprintf(&b, "\n<%s|%s> %s (%d)", it.URL, slackEscape(it.ShortID), slackEscape(truncate(it.Title, 120)), it.Events)
		}
		blocks = append(blocks, map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": b.String()}})
	}
	if m.URL != "" {
		blocks = append(blocks, map[string]any{"type": "actions", "elements": []map[string]any{{
			"type": "button", "text": map[string]any{"type": "plain_text", "text": "Open in " + m.Brand.AppName}, "url": m.URL}}})
	}
	ctx := []map[string]any{}
	if m.Brand.LogoURL != "" {
		ctx = append(ctx, map[string]any{"type": "image", "image_url": m.Brand.LogoURL, "alt_text": m.Brand.AppName})
	}
	ctx = append(ctx, map[string]any{"type": "mrkdwn", "text": slackEscape(m.Brand.Footer)})
	blocks = append(blocks, map[string]any{"type": "context", "elements": ctx})
	return json.Marshal(map[string]any{"text": truncate(fallback, 300), "blocks": blocks})
}

// telegramEscape escapes MarkdownV2's reserved characters.
func telegramEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune("_*[]()~`>#+-=|{}.!\\", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// telegramURL escapes a URL inside (...) of a MarkdownV2 link.
func telegramURL(s string) string { return strings.NewReplacer(`\`, `\\`, `)`, `\)`).Replace(s) }

// renderTelegram returns MarkdownV2 text (at most 4096 characters, Telegram's limit).
func renderTelegram(m Message) string {
	var b strings.Builder
	b.WriteString("*" + telegramEscape(m.Brand.AppName) + "* · " + telegramEscape(m.Title) + "\n")
	if m.Headline != "" {
		if m.URL != "" {
			b.WriteString("[" + telegramEscape(truncate(m.Headline, 300)) + "](" + telegramURL(m.URL) + ")\n")
		} else {
			b.WriteString(telegramEscape(truncate(m.Headline, 300)) + "\n")
		}
	}
	if m.Text != "" {
		b.WriteString(telegramEscape(truncate(m.Text, 1500)) + "\n")
	}
	for _, f := range m.Fields {
		b.WriteString("_" + telegramEscape(f.Name) + "_: " + telegramEscape(truncate(f.Value, 200)) + "\n")
	}
	if d := m.Digest; d != nil {
		fmt.Fprintf(&b, "%s\n", telegramEscape(fmt.Sprintf("%d new issues · %d regressions · %d events", d.NewIssues, d.Regressions, d.Events)))
		for _, it := range d.Top {
			b.WriteString("[" + telegramEscape(it.ShortID) + "](" + telegramURL(it.URL) + ") " + telegramEscape(truncate(it.Title, 100)) + "\n")
		}
	}
	if m.URL != "" && m.Headline == "" {
		b.WriteString("[" + telegramEscape("Open in "+m.Brand.AppName) + "](" + telegramURL(m.URL) + ")\n")
	}
	b.WriteString(telegramEscape(m.Brand.Footer))
	return truncateRunes(b.String(), 4096)
}

// WebhookPayload is the JSON body of a webhook delivery.
type WebhookPayload struct {
	ID        int64          `json:"id"` // delivery id: the same on every retry; receivers dedupe on it
	Event     string         `json:"event"`
	Timestamp time.Time      `json:"timestamp"`
	App       string         `json:"app"`
	Title     string         `json:"title"`
	Headline  string         `json:"headline,omitempty"`
	Text      string         `json:"text,omitempty"`
	URL       string         `json:"url,omitempty"`
	Level     string         `json:"level,omitempty"`
	Project   string         `json:"project,omitempty"`
	Fields    []Field        `json:"fields,omitempty"`
	Digest    *Digest        `json:"digest,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

func renderWebhook(m Message) ([]byte, error) {
	return json.Marshal(WebhookPayload{ID: m.DeliveryID, Event: m.Event, Timestamp: m.At.UTC(), App: m.Brand.AppName,
		Title: m.Title, Headline: m.Headline, Text: m.Text, URL: m.URL, Level: m.Level, Project: m.Project,
		Fields: m.Fields, Digest: m.Digest, Data: m.Data})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 { // do not split a UTF-8 sequence
		cut--
	}
	return s[:cut] + "…"
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func oneLineAll(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
