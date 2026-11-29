package ingest

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// CORS for the envelope endpoint (spec 3).

const (
	corsAllowMethods  = "POST, OPTIONS"
	corsExposeHeaders = "x-sentry-error, x-sentry-rate-limits, retry-after"
	corsMaxAge        = "3600"
)

var corsBaseHeaders = []string{
	"content-type", "content-encoding", "x-sentry-auth", "authorization", "authentication",
	"sentry-trace", "baggage", "x-requested-with", "origin", "accept", "referer", "transfer-encoding",
}

var corsHeaderName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// requestOrigin returns the Origin header, or the scheme+host of Referer when Origin is absent.
// present=false when neither is set.
func requestOrigin(r *http.Request) (origin string, present bool) {
	if o := r.Header.Get("Origin"); o != "" {
		return o, true
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Scheme == "" || u.Host == "" {
			// Unparseable referer: treated as an origin that only "*" allows.
			return "null", true
		}
		return u.Scheme + "://" + u.Host, true
	}
	return "", false
}

// originAllowed applies the matching rules of spec 3. An empty list means ["*"].
func originAllowed(origin string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if strings.TrimSpace(a) == "*" {
			return true
		}
	}
	if origin == "null" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = defaultPort(scheme)
	}
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimSpace(a))
		switch {
		case a == "":
			continue
		case strings.Contains(a, "://"):
			au, err := url.Parse(a)
			if err != nil {
				continue
			}
			ap := au.Port()
			if ap == "" {
				ap = defaultPort(au.Scheme)
			}
			if au.Scheme == scheme && au.Hostname() == host && ap == port {
				return true
			}
		case strings.HasPrefix(a, "*."):
			if strings.HasSuffix(host, a[1:]) && len(host) > len(a)-1 {
				return true
			}
		default:
			if a == host {
				return true
			}
		}
	}
	return false
}

func defaultPort(scheme string) string {
	switch scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// setCORS sets the POST response CORS headers. allowedOrigin is the origin to echo, "" for none.
func setCORS(h http.Header, allowedOrigin string) {
	if allowedOrigin != "" {
		h.Set("Access-Control-Allow-Origin", allowedOrigin)
	}
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", corsExposeHeaders)
}

// preflightAllowHeaders lists the base headers plus valid requested ones.
func preflightAllowHeaders(requested []string) string {
	seen := map[string]bool{}
	out := make([]string, 0, len(corsBaseHeaders)+4)
	for _, h := range corsBaseHeaders {
		seen[h] = true
		out = append(out, h)
	}
	for _, v := range requested {
		for _, name := range strings.Split(v, ",") {
			name = strings.TrimSpace(name)
			if !corsHeaderName.MatchString(name) {
				continue
			}
			l := strings.ToLower(name)
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	return strings.Join(out, ", ")
}
