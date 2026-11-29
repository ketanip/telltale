package monitors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"github.com/ketanip/telltale/internal/platform/netguard"
)

// HTTPDoer sends one uptime request. *http.Client satisfies it.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// ErrBlockedTarget is returned when an uptime request would reach a non-public address.
var ErrBlockedTarget = errors.New("target address is not public (telltale.yml monitors.allow_private_targets)")

// UserAgent is sent with every uptime request.
const UserAgent = "Telltale-Uptime/1"

const (
	maxRedirects     = 5
	maxBodyDrain     = 64 << 10
	maxResultErrText = 200
)

// PublicAddr reports whether addr is a public unicast address an uptime check may reach (netguard.Public,
// shared with the notification clients).
func PublicAddr(addr netip.Addr) bool { return netguard.Public(addr) }

// NewUptimeClient returns the uptime HTTP client. Unless allowPrivate, every connection (the first
// request and each redirect, after DNS resolution) is refused when the address dialled is not public:
// the check runs in the dialer's Control hook on the actual IP, so DNS rebinding cannot get around it.
// No proxy from the environment is used (D19: configuration only from telltale.yml). Redirects are
// followed per request (see runCheck), at most 5.
func NewUptimeClient(allowPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: -1}
	if !allowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrBlockedTarget, address)
			}
			if !PublicAddr(ap.Addr()) {
				return fmt.Errorf("%w: %s", ErrBlockedTarget, ap.Addr())
			}
			return nil
		}
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          0,
		DisableKeepAlives:     true, // every check measures a fresh connection, like an outside visitor
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 0, // the per-request context bounds the whole check
	}
	return &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if follow, _ := req.Context().Value(followKey{}).(bool); !follow {
			return http.ErrUseLastResponse
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}}
}

type followKey struct{}

// runCheck makes one uptime request and reports the result; ok is whether it counts as up.
func runCheck(ctx context.Context, c HTTPDoer, u *Uptime) (res UptimeResult, ok bool) {
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, followKey{}, u.FollowRedirects), u.Timeout)
	defer cancel()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, u.Method, u.URL, nil)
	if err != nil {
		return UptimeResult{Error: shortErr(err)}, false
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := c.Do(req)
	res.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			res.Error = fmt.Sprintf("timeout after %s", u.Timeout)
		} else {
			res.Error = shortErr(err)
		}
		return res, false
	}
	_, _ = io.CopyN(io.Discard, resp.Body, maxBodyDrain)
	_ = resp.Body.Close()
	res.StatusCode = resp.StatusCode
	if u.ExpectedStatus != 0 {
		ok = resp.StatusCode == u.ExpectedStatus
	} else {
		ok = resp.StatusCode >= 200 && resp.StatusCode < 300
	}
	if !ok {
		res.Error = fmt.Sprintf("status %d", resp.StatusCode)
	}
	return res, ok
}

func shortErr(err error) string {
	s := err.Error()
	if errors.Is(err, ErrBlockedTarget) {
		s = ErrBlockedTarget.Error()
	}
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > maxResultErrText {
		s = s[:maxResultErrText]
	}
	return s
}
