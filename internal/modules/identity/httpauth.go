package identity

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/ketanip/telltale/internal/platform/activity"
)

// HTTP helpers for the UI/API layer (task 5.4): session cookies, the CSRF origin check, session middleware
// and the IP allowlist. They hold no routes; the server mounts them.

// CookieConfig is the session cookie, derived from telltale.yml `url` (D19, D24): Secure and the __Host-
// prefix when the URL is https, always HttpOnly, SameSite=Lax, Path=/ and no Domain.
type CookieConfig struct {
	Name   string
	Secure bool
}

// Cookie names.
const (
	cookieNameSecure = "__Host-telltale_session"
	cookieNamePlain  = "telltale_session"
)

// NewCookieConfig derives the cookie settings from the public base URL (config.BaseURL()).
func NewCookieConfig(baseURL string) (CookieConfig, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return CookieConfig{}, errors.New("identity: base URL must be an absolute URL")
	}
	if u.Scheme == "https" {
		return CookieConfig{Name: cookieNameSecure, Secure: true}, nil
	}
	return CookieConfig{Name: cookieNamePlain}, nil
}

func (c CookieConfig) cookie(value string, expires time.Time, maxAge int) *http.Cookie {
	return &http.Cookie{Name: c.Name, Value: value, Path: "/", Expires: expires, MaxAge: maxAge,
		Secure: c.Secure, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

// Set writes the session cookie for ns.
func (c CookieConfig) Set(w http.ResponseWriter, ns NewSession) {
	http.SetCookie(w, c.cookie(ns.Token, ns.ExpiresAt, 0))
}

// Clear removes the session cookie (sign-out).
func (c CookieConfig) Clear(w http.ResponseWriter) {
	http.SetCookie(w, c.cookie("", time.Unix(0, 0), -1))
}

// Token returns the session token from r's cookie, or "".
func (c CookieConfig) Token(r *http.Request) string {
	ck, err := r.Cookie(c.Name)
	if err != nil {
		return ""
	}
	return ck.Value
}

// ErrBadOrigin is returned by CheckOrigin.
var ErrBadOrigin = errors.New("identity: request origin does not match the configured url")

// CheckOrigin is the CSRF check (D24): the request's Origin header (or, without one, the Referer) must have
// the scheme and host of baseURL. Safe methods (GET, HEAD, OPTIONS) always pass.
func CheckOrigin(r *http.Request, baseURL string) error {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	}
	want, err := url.Parse(baseURL)
	if err != nil {
		return ErrBadOrigin
	}
	src := r.Header.Get("Origin")
	if src == "" || src == "null" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return ErrBadOrigin
	}
	got, err := url.Parse(src)
	if err != nil || !strings.EqualFold(got.Scheme, want.Scheme) || !strings.EqualFold(got.Host, want.Host) {
		return ErrBadOrigin
	}
	return nil
}

// CSRF returns middleware that applies CheckOrigin to requests carrying the session cookie. Requests
// authenticated by an API/agent token (no cookie) are not exposed to CSRF and pass.
func CSRF(baseURL string, c CookieConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.Token(r) != "" {
				if err := CheckOrigin(r, baseURL); err != nil {
					writeError(w, http.StatusForbidden, "bad_origin", err)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

type sessionKey struct{}

// WithSession returns ctx carrying sess.
func WithSession(ctx context.Context, sess *Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, sess)
}

// SessionFrom returns the session put on ctx by SessionMiddleware, or nil.
func SessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}

// SessionMiddleware authenticates the session cookie, if any, and puts the *Session on the request context
// (SessionFrom). A missing or invalid cookie is not an error here (the cookie is cleared when invalid); use
// RequireSession on routes that need a person.
func (s *Service) SessionMiddleware(c CookieConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tok := c.Token(r); tok != "" {
				sess, err := s.Authenticate(r.Context(), tok)
				switch {
				case err == nil:
					sess.Via = activity.ViaUI
					r = r.WithContext(WithSession(r.Context(), sess))
				case errors.Is(err, ErrSessionInvalid):
					c.Clear(w)
				default:
					s.log.Error("session check failed", "err", err)
					writeError(w, http.StatusServiceUnavailable, "unavailable", errors.New("try again shortly"))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireSession answers 401 when no session is on the context, and 403 with code password_change or
// 2fa_setup while the session is restricted (D24: forced password change, required 2FA setup). Mount the
// routes that resolve a restriction (change password, TOTP setup, sign-out, "who am I") with
// RequireSessionAllowRestricted instead.
func RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := SessionFrom(r.Context())
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", ErrSessionInvalid)
			return
		}
		if err := sess.RestrictionError(); err != nil {
			writeError(w, http.StatusForbidden, sess.Restriction(), err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireSessionAllowRestricted answers 401 when no session is on the context.
func RequireSessionAllowRestricted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if SessionFrom(r.Context()) == nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", ErrSessionInvalid)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, status int, code string, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": err.Error()})
}

// ClientIP returns the client address of r: RemoteAddr, or, when RemoteAddr is one of the trusted proxies
// (server.trusted_proxies), the right-most X-Forwarded-For entry that is not itself a trusted proxy.
func ClientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	addr = addr.Unmap()
	if !inPrefixes(addr, trusted) {
		return addr
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		a = a.Unmap()
		if !inPrefixes(a, trusted) {
			return a
		}
		addr = a
	}
	return addr
}

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// IPAllowlist returns middleware that answers 403 to clients outside allow (auth.ip_allowlist,
// config.Auth.ParsedIPAllowlist). An empty list allows everyone. Mount it on the UI and management API only,
// never on ingest (D26). clientIP resolves the address (e.g. ClientIP with the trusted proxies).
func IPAllowlist(allow []netip.Prefix, clientIP func(*http.Request) netip.Addr) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if len(allow) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := clientIP(r)
			if !ip.IsValid() || !inPrefixes(ip, allow) {
				writeError(w, http.StatusForbidden, "ip_not_allowed", errors.New("this address may not use Telltale"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
