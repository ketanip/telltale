package ingest

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Authentication (spec 4) and client IP (spec 3).

// transportAuth is what sources 1–3 yielded.
type transportAuth struct {
	key    string // raw sentry_key as sent (not yet validated); "" when no source had one
	client string // sentry_client
}

// parseSentryAuth parses `Sentry k=v, k=v`. ok=false when the header does not use the Sentry scheme.
func parseSentryAuth(h string) (pairs map[string]string, ok bool) {
	h = strings.TrimSpace(h)
	if len(h) < 7 || !strings.EqualFold(h[:6], "sentry") || (h[6] != ' ' && h[6] != '\t') {
		return nil, false
	}
	pairs = map[string]string{}
	for _, part := range strings.Split(h[7:], ",") {
		name, value, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		if name != "" {
			if _, dup := pairs[name]; !dup {
				pairs[name] = value
			}
		}
	}
	return pairs, true
}

// findTransportAuth applies the precedence of spec 4.1 sources 1–3: the first source that has a
// sentry_key wins. sentry_client comes from the winning source.
func findTransportAuth(r *http.Request) transportAuth {
	for _, name := range []string{"X-Sentry-Auth", "Authorization"} {
		for _, v := range r.Header.Values(name) {
			if p, ok := parseSentryAuth(v); ok && p["sentry_key"] != "" {
				return transportAuth{key: p["sentry_key"], client: p["sentry_client"]}
			}
		}
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		// Lenient: parse what can be parsed.
		q = lenientQuery(r.URL.RawQuery)
	}
	if k := q.Get("sentry_key"); k != "" {
		return transportAuth{key: k, client: q.Get("sentry_client")}
	}
	return transportAuth{}
}

func lenientQuery(raw string) url.Values {
	v := url.Values{}
	for _, part := range strings.Split(raw, "&") {
		k, val, _ := strings.Cut(part, "=")
		k, err1 := url.QueryUnescape(k)
		val, err2 := url.QueryUnescape(val)
		if err1 == nil && err2 == nil && k != "" {
			v.Add(k, val)
		}
	}
	return v
}

// normalizeKey lowercases and validates a public key (32 hex).
func normalizeKey(k string) (string, bool) {
	k = strings.ToLower(strings.TrimSpace(k))
	if len(k) != 32 {
		return "", false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return k, true
}

// parseDSN extracts the public key and project id from an envelope header dsn.
func parseDSN(dsn string) (key string, projectID int64, ok bool) {
	u, err := url.Parse(dsn)
	if err != nil || u.User == nil {
		return "", 0, false
	}
	key = u.User.Username()
	path := strings.TrimRight(u.Path, "/")
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return "", 0, false
	}
	id, err := strconv.ParseInt(path[i+1:], 10, 64)
	if err != nil || id <= 0 {
		return key, 0, key != ""
	}
	return key, id, key != ""
}

// clientIP returns the TCP peer, or the right-most X-Forwarded-For address that is not a trusted proxy
// when the peer is one (spec 3, D19).
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	peer = peer.Unmap()
	if !isTrusted(peer, trusted) {
		return peer.String()
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		a = a.Unmap()
		if !isTrusted(a, trusted) {
			return a.String()
		}
	}
	return peer.String()
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
