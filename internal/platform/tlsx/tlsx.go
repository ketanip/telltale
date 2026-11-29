// Package tlsx sets up HTTPS for `telltale serve` from server.tls (D19, task 7.3):
//
//   - auto: certificates from Let's Encrypt (or another ACME CA) for the url's host, obtained on the first
//     HTTPS request and renewed before expiry by golang.org/x/crypto/acme/autocert. Challenges: TLS-ALPN-01 on
//     the HTTPS port and HTTP-01 on the redirect listener (:80). Certificates and the account key are cached
//     in data_dir/acme so restarts do not ask again.
//   - manual: your PEM certificate and key, re-read on SIGHUP (Reload) and when the files change (Watch).
//   - off: plain HTTP behind a reverse proxy.
//
// The redirect listener sends every plain-HTTP request to the same path on the url (308, method kept).
package tlsx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/ketanip/telltale/internal/platform/config"
)

// Setup is the HTTPS configuration of one server.
type Setup struct {
	Mode string
	// TLSConfig goes on the main http.Server; nil when mode is off.
	TLSConfig *tls.Config
	// Redirect is the plain-HTTP server (redirect, and in auto the HTTP-01 challenge); nil when not wanted.
	Redirect *http.Server

	manager *autocert.Manager
	certs   *CertReloader
	log     *slog.Logger
}

// New builds the setup for cfg. It touches only local files (the manual certificate, the auto cache folder);
// auto contacts the ACME server later, on the first TLS handshake for the url's host.
func New(cfg *config.Config, logger *slog.Logger) (*Setup, error) {
	if logger == nil {
		logger = slog.Default()
	}
	t := cfg.Server.TLS
	s := &Setup{Mode: t.Mode, log: logger.With("component", "tls")}
	switch t.Mode {
	case config.TLSOff:
		return s, nil
	case config.TLSManual:
		r, err := NewCertReloader(cfg.TLSCertFile(), cfg.TLSKeyFile())
		if err != nil {
			return nil, err
		}
		s.certs = r
		s.TLSConfig = &tls.Config{
			MinVersion:     tls.VersionTLS12,
			NextProtos:     []string{"h2", "http/1.1"},
			GetCertificate: r.GetCertificate,
		}
		if leaf := r.Leaf(); leaf != nil {
			if err := leaf.VerifyHostname(cfg.URLHost()); err != nil {
				s.log.Warn("the certificate does not cover the url's host", "host", cfg.URLHost(), "err", err)
			}
		}
	case config.TLSAuto:
		dir := cfg.ACMECacheDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("server.tls.cache_dir: %w", err)
		}
		s.manager = &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			Cache:      autocert.DirCache(dir),
			HostPolicy: autocert.HostWhitelist(cfg.URLHost()),
			Email:      t.Email,
			Client:     &acme.Client{DirectoryURL: t.ACMEDirectory},
		}
		s.TLSConfig = s.manager.TLSConfig() // GetCertificate plus the acme-tls/1 protocol for TLS-ALPN-01
		s.TLSConfig.MinVersion = tls.VersionTLS12
	default:
		return nil, fmt.Errorf("server.tls.mode %q", t.Mode)
	}
	if t.RedirectListen != "" {
		var h http.Handler = RedirectHandler(cfg.BaseURL())
		if s.manager != nil {
			h = s.manager.HTTPHandler(h) // answers /.well-known/acme-challenge/, redirects the rest
		}
		s.Redirect = &http.Server{
			Addr:              t.RedirectListen,
			Handler:           h,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}
	return s, nil
}

// Enabled reports whether the main server serves HTTPS.
func (s *Setup) Enabled() bool { return s.TLSConfig != nil }

// Reload re-reads the manual certificate (SIGHUP). It is a no-op in auto and off.
func (s *Setup) Reload() error {
	if s.certs == nil {
		return nil
	}
	if err := s.certs.Reload(); err != nil {
		s.log.Error("certificate reload failed; keeping the current certificate", "err", err)
		return err
	}
	s.log.Info("certificate reloaded", "not_after", s.certs.Leaf().NotAfter)
	return nil
}

// Watch re-reads the manual certificate when its files change, checking every interval, until ctx is done.
func (s *Setup) Watch(ctx context.Context, interval time.Duration) {
	if s.certs == nil {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if s.certs.Changed() {
				_ = s.Reload()
			}
		}
	}
}

// RedirectHandler sends every request to the same path and query under baseURL with 308 Permanent Redirect.
func RedirectHandler(baseURL string) http.Handler {
	base := strings.TrimRight(baseURL, "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := base + r.URL.RequestURI()
		if !strings.HasPrefix(r.URL.RequestURI(), "/") {
			target = base + "/"
		}
		w.Header().Set("Connection", "close")
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
	})
}

// CertReloader serves a certificate from PEM files and can re-read them.
type CertReloader struct {
	certFile, keyFile string
	cert              atomic.Pointer[tls.Certificate]
	mu                sync.Mutex
	stamp             string
}

// NewCertReloader loads the pair once; a bad pair is an error.
func NewCertReloader(certFile, keyFile string) (*CertReloader, error) {
	r := &CertReloader{certFile: certFile, keyFile: keyFile}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload re-reads both files. On error the previous certificate stays in use.
func (r *CertReloader) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stamp := r.fileStamp()
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return fmt.Errorf("server.tls: load %s and %s: %w", r.certFile, r.keyFile, err)
	}
	if c.Leaf == nil && len(c.Certificate) > 0 {
		c.Leaf, _ = x509.ParseCertificate(c.Certificate[0])
	}
	r.cert.Store(&c)
	r.stamp = stamp
	return nil
}

// Changed reports whether either file's size or modification time differs from the last successful load.
func (r *CertReloader) Changed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fileStamp() != r.stamp
}

func (r *CertReloader) fileStamp() string {
	var b strings.Builder
	for _, p := range []string{r.certFile, r.keyFile} {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%d/%d;", fi.Size(), fi.ModTime().UnixNano())
		} else {
			b.WriteString("missing;")
		}
	}
	return b.String()
}

// GetCertificate is tls.Config.GetCertificate.
func (r *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c := r.cert.Load()
	if c == nil {
		return nil, errors.New("no certificate loaded")
	}
	return c, nil
}

// Leaf is the current certificate (nil if it could not be parsed).
func (r *CertReloader) Leaf() *x509.Certificate {
	if c := r.cert.Load(); c != nil {
		return c.Leaf
	}
	return nil
}

// CachedCertificate reads the certificate autocert cached for host in cacheDir (auto mode), for doctor. It returns
// os.ErrNotExist when none has been obtained yet.
func CachedCertificate(cacheDir, host string) (*x509.Certificate, error) {
	var raw []byte
	var err error
	for _, name := range []string{host, host + "+rsa"} {
		if raw, err = os.ReadFile(filepath.Join(cacheDir, name)); err == nil {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			return nil, errors.New("no certificate in the cached file")
		}
		if b.Type == "CERTIFICATE" {
			return x509.ParseCertificate(b.Bytes)
		}
	}
}

// LoadLeaf reads the first certificate of a PEM file (manual mode), for doctor.
func LoadLeaf(certFile string) (*x509.Certificate, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return nil, err
	}
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			return nil, fmt.Errorf("%s: no PEM certificate found", certFile)
		}
		if b.Type == "CERTIFICATE" {
			return x509.ParseCertificate(b.Bytes)
		}
	}
}
