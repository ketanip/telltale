package notifications

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	neturl "net/url"
	"syscall"
	"time"

	"github.com/ketanip/telltale/internal/platform/netguard"
)

// ErrPrivateTarget is returned when a channel URL resolves to a loopback, private, link-local or otherwise
// internal address and notifications.allow_private_targets is false (SSRF guard).
var ErrPrivateTarget = errors.New("notifications: target address is private or local (notifications.allow_private_targets)")

// NewHTTPClient returns the client of the HTTP adapters: no redirects followed (a redirect could point
// inside the network), a timeout per request, and unless allowPrivate a dialer that refuses internal
// addresses after DNS resolution, so a DNS name cannot smuggle one in.
func NewHTTPClient(allowPrivate bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: timeout}
	if !allowPrivate {
		d.Control = func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if privateAddr(ip) {
				return ErrPrivateTarget
			}
			return nil
		}
	}
	tr := &http.Transport{
		Proxy:                 nil, // never through an environment proxy (D19: no environment variables)
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// privateAddr: anything netguard does not call public (loopback, private, link-local, CGNAT, reserved,
// 0.0.0.0/8, 6to4 and NAT64 embeddings, ...).
func privateAddr(ip netip.Addr) bool { return !netguard.Public(ip) }

// postJSON POSTs body and returns the status; 2xx is success. 408, 429 and 5xx are retried; other 4xx are
// permanent. The response body (first 512 bytes) goes into the error.
func postJSON(ctx context.Context, c *http.Client, url string, body []byte, header http.Header) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytesReader(body))
	if err != nil {
		return Result{}, Permanent(errors.New("invalid target URL")) // the URL itself may be a secret
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Telltale-Notifications/1")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, ErrPrivateTarget) {
			return Result{}, Permanent(ErrPrivateTarget)
		}
		// Never log the URL: Slack webhook URLs and Telegram bot tokens are secrets.
		var ue *neturl.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Result{}, fmt.Errorf("POST: %w", err)
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	res := Result{Code: resp.StatusCode}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return res, nil
	case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return res, fmt.Errorf("HTTP %d: %s", resp.StatusCode, oneLine(string(snippet)))
	default:
		return res, Permanent(fmt.Errorf("HTTP %d: %s", resp.StatusCode, oneLine(string(snippet))))
	}
}
