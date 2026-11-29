package filters

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Filter names, used as the `filtered:<name>` outcome reason and as the JSON toggle names.
const (
	NameBrowserExtensions = "browser_extensions"
	NameLocalhost         = "localhost"
	NameWebCrawlers       = "web_crawlers"
	NameLegacyBrowsers    = "legacy_browsers"
	NameErrorMessages     = "error_messages"
	NameReleases          = "releases"
	NameDiscardedHash     = "discarded_hash"
)

// Limits enforced by Validate (and applied silently by Compile).
const (
	MaxPatterns      = 100
	MaxPatternLength = 256
	MaxRules         = 20
	MaxHashes        = 1000
)

// LegacyBrowserRule filters a browser whose major version is at most MaxVersion.
// Browser is one of: ie, edge, opera, safari, android, chrome, firefox (aliases such as "Internet Explorer",
// "MSIE", "Mobile Safari" are accepted, case-insensitively).
type LegacyBrowserRule struct {
	Browser    string `json:"browser"`
	MaxVersion int    `json:"max_version"`
}

// FilterConfig is a project's inbound filter settings, stored as JSON in projects.inbound_filters.
// The zero value filters nothing.
type FilterConfig struct {
	// BrowserExtensions drops errors caused by browser extensions.
	BrowserExtensions bool `json:"browser_extensions"`
	// Localhost drops events from localhost (request URL host or user IP is loopback).
	Localhost bool `json:"localhost"`
	// WebCrawlers drops events whose User-Agent is a crawler or bot.
	WebCrawlers bool `json:"web_crawlers"`
	// LegacyBrowsers drops events from old browsers. LegacyBrowserRules lists them; when empty,
	// DefaultLegacyBrowserRules apply.
	LegacyBrowsers     bool                `json:"legacy_browsers"`
	LegacyBrowserRules []LegacyBrowserRule `json:"legacy_browser_rules,omitempty"`
	// ErrorMessages are case-insensitive globs (* any run, ? one character) matched against the whole of
	// "type: value" and of value of every exception, and against the message. Write *text* to match a part.
	ErrorMessages []string `json:"error_messages,omitempty"`
	// Releases are case-insensitive globs matched against the whole release string.
	Releases []string `json:"releases,omitempty"`
	// DiscardedHashes are grouping fingerprint hashes whose future events are dropped (D15). The grouper
	// computes the hash; see the package doc for how it reaches the filter.
	DiscardedHashes []string `json:"discarded_hashes,omitempty"`
}

// DefaultConfig is the setting a new project starts with: extensions and crawlers on, everything else off.
// Localhost stays off because developers test against their local machines, and every captured conformance
// fixture comes from 127.0.0.1.
func DefaultConfig() FilterConfig {
	return FilterConfig{BrowserExtensions: true, WebCrawlers: true}
}

// DefaultLegacyBrowserRules mirrors Sentry's legacy-browser subfilters: IE 10 and older, Edge before 79
// (EdgeHTML), Opera before 15 (Presto), Android stock browser before 4, Safari before 6.
func DefaultLegacyBrowserRules() []LegacyBrowserRule {
	return []LegacyBrowserRule{
		{Browser: "ie", MaxVersion: 10},
		{Browser: "edge", MaxVersion: 78},
		{Browser: "opera", MaxVersion: 14},
		{Browser: "android", MaxVersion: 3},
		{Browser: "safari", MaxVersion: 5},
	}
}

// ParseConfig reads the stored JSON column. Empty input or JSON null is the zero config.
func ParseConfig(raw []byte) (FilterConfig, error) {
	var c FilterConfig
	if len(strings.TrimSpace(string(raw))) == 0 {
		return c, nil
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return FilterConfig{}, fmt.Errorf("inbound filters: %w", err)
	}
	return c, nil
}

// Validate checks a config before it is saved. Compile is lenient (it skips what it cannot use); the
// projects service should call Validate and reject the request instead.
func (c FilterConfig) Validate() error {
	checkGlobs := func(field string, list []string) error {
		if len(list) > MaxPatterns {
			return fmt.Errorf("%s: at most %d patterns", field, MaxPatterns)
		}
		for i, p := range list {
			if strings.TrimSpace(p) == "" {
				return fmt.Errorf("%s[%d]: empty pattern", field, i)
			}
			if len(p) > MaxPatternLength {
				return fmt.Errorf("%s[%d]: longer than %d characters", field, i, MaxPatternLength)
			}
		}
		return nil
	}
	if err := checkGlobs(NameErrorMessages, c.ErrorMessages); err != nil {
		return err
	}
	if err := checkGlobs(NameReleases, c.Releases); err != nil {
		return err
	}
	if len(c.LegacyBrowserRules) > MaxRules {
		return fmt.Errorf("legacy_browser_rules: at most %d rules", MaxRules)
	}
	for i, r := range c.LegacyBrowserRules {
		if normalizeBrowserName(r.Browser) == bUnknown {
			return fmt.Errorf("legacy_browser_rules[%d]: unknown browser %q", i, r.Browser)
		}
		if r.MaxVersion < 0 || r.MaxVersion > 1000 {
			return fmt.Errorf("legacy_browser_rules[%d]: max_version out of range", i)
		}
	}
	if len(c.DiscardedHashes) > MaxHashes {
		return fmt.Errorf("discarded_hashes: at most %d hashes", MaxHashes)
	}
	for i, h := range c.DiscardedHashes {
		if strings.TrimSpace(h) == "" {
			return fmt.Errorf("discarded_hashes[%d]: empty hash", i)
		}
	}
	return nil
}
