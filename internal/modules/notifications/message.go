package notifications

import (
	"bytes"
	"strings"
	"time"
)

// Message is what is sent, independent of the channel; each adapter renders it (templates.go). It is stored
// in notification_deliveries.message as JSON, so a retry after a restart sends the same thing. Brand and
// DeliveryID are filled at send time.
type Message struct {
	// Event names what happened: issue_created, issue_regressed, issue_unsnoozed, frequency, user_count,
	// escalation, monitor_missed, monitor_failed, monitor_recovered, test, digest, …
	Event string `json:"event"`
	// Title is the short heading ("New issue in web-shop"); Headline the subject's own title (the issue title).
	Title    string  `json:"title"`
	Headline string  `json:"headline,omitempty"`
	Text     string  `json:"text,omitempty"`
	URL      string  `json:"url,omitempty"` // absolute link to the subject, from config.BaseURL()
	Level    string  `json:"level,omitempty"`
	Project  string  `json:"project,omitempty"`
	Fields   []Field `json:"fields,omitempty"`
	Digest   *Digest `json:"digest,omitempty"`
	// Data is machine-readable detail for webhooks (issue id, short id, rule id, …).
	Data map[string]any `json:"data,omitempty"`
	At   time.Time      `json:"at"`

	Brand      Brand `json:"-"`
	DeliveryID int64 `json:"-"`
}

// Field is a labelled value shown under the message.
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Brand is the branding of notifications (D25): app name, logo, footer and links.
type Brand struct {
	AppName     string
	LogoURL     string // absolute; "" = no logo
	BaseURL     string
	Footer      string
	SettingsURL string // personal notification settings
}

// Digest is the weekly summary of one user (8.4).
type Digest struct {
	From        time.Time     `json:"from"`
	To          time.Time     `json:"to"`
	Timezone    string        `json:"timezone"`
	NewIssues   int           `json:"new_issues"`
	Regressions int           `json:"regressions"`
	Events      int64         `json:"events"`
	Top         []DigestIssue `json:"top,omitempty"`          // most events in the period
	New         []DigestIssue `json:"new,omitempty"`          // newest first, at most 10
	Regressed   []DigestIssue `json:"regressed,omitempty"`    // at most 10
	Assigned    []DigestIssue `json:"assigned,omitempty"`     // unresolved, assigned to the user
	AssignedNum int           `json:"assigned_num,omitempty"` // total unresolved assigned
}

// DigestIssue is one issue line of a digest.
type DigestIssue struct {
	ShortID string `json:"short_id"` // WEB-SHOP-142
	Title   string `json:"title"`
	Project string `json:"project"`
	Events  int64  `json:"events"`
	URL     string `json:"url"`
}

// DefaultAssetPath is where identity serves branding images; {kind} is logo_light, logo_dark or favicon.
// It is a parameter of BuildBrand so the API can move it.
const DefaultAssetPath = "/api/v1/branding/assets/{kind}"

// DefaultSettingsPath is the personal notification settings page of the UI.
const DefaultSettingsPath = "/settings/notifications"

// BuildBrand builds the notification branding from identity's branding: appName (identity.Branding.AppName),
// the asset kinds that are set, the public base URL (config.BaseURL()) and the asset path template. E-mail
// clients mostly show a light background, so the light logo is preferred.
func BuildBrand(appName string, assetKinds []string, baseURL, assetPath string) Brand {
	if appName == "" {
		appName = "Telltale"
	}
	if assetPath == "" {
		assetPath = DefaultAssetPath
	}
	base := strings.TrimRight(baseURL, "/")
	b := Brand{AppName: appName, BaseURL: base, SettingsURL: base + DefaultSettingsPath}
	for _, want := range []string{"logo_light", "logo_dark"} {
		for _, k := range assetKinds {
			if k == want && b.LogoURL == "" {
				b.LogoURL = base + strings.ReplaceAll(assetPath, "{kind}", k)
			}
		}
	}
	b.Footer = "Sent by " + appName + " · " + base
	return b
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

// oneLine trims s to one line of at most 300 bytes for error messages.
func oneLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
