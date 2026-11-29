package filters

import "strings"

type browser uint8

const (
	bUnknown browser = iota
	bIE
	bEdge
	bOpera
	bSafari
	bAndroid
	bChrome
	bFirefox
	numBrowsers
)

// normalizeBrowserName maps a rule name or a contexts.browser name ("Mobile Safari", "IE", "Edge Mobile",
// "Chrome Mobile iOS", ...) to a browser.
func normalizeBrowserName(name string) browser {
	n := strings.ToLower(strings.TrimSpace(name))
	switch {
	case n == "":
		return bUnknown
	case strings.Contains(n, "edge"):
		return bEdge
	case strings.Contains(n, "opera"):
		return bOpera
	case n == "ie" || n == "msie" || strings.HasPrefix(n, "ie ") || strings.Contains(n, "explorer"):
		return bIE
	case strings.Contains(n, "android"):
		return bAndroid
	case strings.Contains(n, "chrome"):
		return bChrome
	case strings.Contains(n, "firefox"):
		return bFirefox
	case strings.Contains(n, "safari"):
		return bSafari
	}
	return bUnknown
}

// majorVersion reads the leading digits of s ("11.0.2" -> 11). -1 when there are none.
func majorVersion(s string) int {
	s = strings.TrimLeft(s, " vV")
	n, digits := 0, 0
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9' && digits < 6; i++ {
		n = n*10 + int(s[i]-'0')
		digits++
	}
	if digits == 0 {
		return -1
	}
	return n
}

// tokenVersion returns the major version after token (e.g. "Chrome/") in ua, or -1.
func tokenVersion(ua, token string) int {
	i := strings.Index(ua, token)
	if i < 0 {
		return -1
	}
	return majorVersion(ua[i+len(token):])
}

// parseUA is a small User-Agent parser covering the browsers the legacy filter has rules for. ok is false
// for anything else (servers, SDKs, curl, unknown browsers). The checks are ordered because UAs carry the
// tokens of the engines they imitate (Edge says Chrome and Safari, Chrome says Safari, ...).
func parseUA(ua string) (b browser, major int, ok bool) {
	if ua == "" {
		return bUnknown, 0, false
	}
	// Opera: modern (OPR/), Presto (Opera/9.80 ... Version/12), Mini.
	if strings.Contains(ua, "OPR/") {
		return bOpera, tokenVersion(ua, "OPR/"), true
	}
	if strings.Contains(ua, "Opera") {
		v := tokenVersion(ua, "Version/")
		if v < 0 {
			v = tokenVersion(ua, "Opera/")
		}
		if v < 0 {
			v = tokenVersion(ua, "Opera ")
		}
		return bOpera, v, v >= 0
	}
	// Edge: EdgeHTML (Edge/12-18) and Chromium (Edg/, EdgA/, EdgiOS/).
	for _, t := range [...]string{"Edge/", "Edg/", "EdgA/", "EdgiOS/"} {
		if v := tokenVersion(ua, t); v >= 0 {
			return bEdge, v, true
		}
	}
	// Internet Explorer: MSIE n, or Trident/n (IE 11 has no MSIE token).
	if v := tokenVersion(ua, "MSIE "); v >= 0 {
		return bIE, v, true
	}
	if t := tokenVersion(ua, "Trident/"); t >= 0 {
		if v := tokenVersion(ua, "rv:"); v >= 0 {
			return bIE, v, true
		}
		return bIE, t + 4, true
	}
	if v := tokenVersion(ua, "Firefox/"); v >= 0 {
		return bFirefox, v, true
	}
	if v := tokenVersion(ua, "FxiOS/"); v >= 0 {
		return bFirefox, v, true
	}
	if v := tokenVersion(ua, "CriOS/"); v >= 0 {
		return bChrome, v, true
	}
	if v := tokenVersion(ua, "Chrome/"); v >= 0 {
		return bChrome, v, true
	}
	// Android stock browser: "Android 2.3.6 ... Version/4.0 Mobile Safari/533.1" (no Chrome token). The
	// version that matters is the Android release, not the WebKit "Version/".
	if strings.Contains(ua, "Android") && strings.Contains(ua, "Version/") {
		if v := tokenVersion(ua, "Android "); v >= 0 {
			return bAndroid, v, true
		}
	}
	if strings.Contains(ua, "Safari/") {
		if v := tokenVersion(ua, "Version/"); v >= 0 {
			return bSafari, v, true
		}
	}
	return bUnknown, 0, false
}

// Web crawlers and monitoring bots (lowercase substrings of the User-Agent). Compact on purpose: generic
// words catch most bots ("bot" also covers Googlebot, bingbot, AhrefsBot, SemrushBot, Applebot, DuckDuckBot,
// Twitterbot, LinkedInBot, MJ12bot, PetalBot, ...), then well-known ones that do not say so. Plain HTTP clients
// (curl, python-requests) are not listed: a developer poking an API is not a crawler.
// Headless Chrome is NOT listed: it is what test runners use, and spec fixtures carry it.
var crawlerTokens = [...]string{
	"bot", "crawl", "spider", "slurp", "scraper",
	"mediapartners-google", "feedfetcher", "google-inspectiontool", "storebot-google", "bingpreview",
	"facebookexternalhit", "facebot", "ia_archiver", "yandex", "baiduspider", "bytespider",
	"embedly", "quora link preview", "pingdom", "uptimerobot", "statuscake", "site24x7", "gtmetrix",
	"chrome-lighthouse", "pagespeed",
}

func isCrawlerUA(ua string) bool {
	if ua == "" {
		return false
	}
	for _, t := range crawlerTokens {
		if foldIndex(ua, t) >= 0 {
			return true
		}
	}
	return false
}
