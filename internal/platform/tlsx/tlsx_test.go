package tlsx

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ketanip/telltale/internal/platform/config"
)

// selfSigned writes a self-signed certificate for host (made up) to dir and returns the file paths.
func selfSigned(t *testing.T, dir, host string, serial int64) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(30 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	cert, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, keyFile
}

func load(t *testing.T, dir, yml string) *config.Config {
	t.Helper()
	p := filepath.Join(dir, "telltale.yml")
	if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestManualServesAndReloads(t *testing.T) {
	dir := t.TempDir()
	selfSigned(t, dir, "telltale.example.test", 1)
	cfg := load(t, dir, `url: https://telltale.example.test
server:
  listen: ":8443"
  tls: {mode: manual, cert_file: tls.crt, key_file: tls.key, redirect_listen: ":8080"}
`)
	s, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled() || s.Redirect == nil || s.Redirect.Addr != ":8080" {
		t.Fatalf("setup = %+v", s)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hi") }))
	srv.TLS = s.TLSConfig
	srv.StartTLS()
	defer srv.Close()

	serial := func() int64 {
		conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, ServerName: "telltale.example.test"}) //nolint:gosec // self-signed test certificate
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		return conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
	}
	if got := serial(); got != 1 {
		t.Fatalf("serial = %d, want 1", got)
	}

	// A renewed certificate on disk is picked up by Watch without a restart.
	time.Sleep(10 * time.Millisecond)
	selfSigned(t, dir, "telltale.example.test", 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Watch(ctx, 10*time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for serial() != 2 {
		if time.Now().After(deadline) {
			t.Fatal("renewed certificate not picked up")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// A broken file keeps the current certificate.
	if err := os.WriteFile(filepath.Join(dir, "tls.crt"), []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(); err == nil {
		t.Fatal("Reload accepted a broken certificate")
	}
	if got := serial(); got != 2 {
		t.Fatalf("after a failed reload serial = %d, want 2", got)
	}
}

func TestManualRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	cfg := load(t, dir, "url: https://telltale.example.test\nserver:\n  tls: {mode: manual, cert_file: missing.crt, key_file: missing.key}\n")
	if _, err := New(cfg, nil); err == nil || !strings.Contains(err.Error(), "missing.crt") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedirectHandler(t *testing.T) {
	h := RedirectHandler("https://telltale.example.test")
	for in, want := range map[string]string{
		"/":                        "https://telltale.example.test/",
		"/api/1/envelope/?x=1&y=2": "https://telltale.example.test/api/1/envelope/?x=1&y=2",
		"/issues/42":               "https://telltale.example.test/issues/42",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://telltale.example.test"+in, nil))
		if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != want {
			t.Errorf("%s: %d %q, want 308 %q", in, rec.Code, rec.Header().Get("Location"), want)
		}
	}
}

func TestAutoNeverContactsACMEAtSetup(t *testing.T) {
	dir := t.TempDir()
	// The ACME directory points at a closed local port: any contact would fail loudly.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg := load(t, dir, `url: https://telltale.example.test
server:
  tls: {mode: auto, email: ops@example.test, acme_directory: "https://`+addr+`/directory"}
`)
	s, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Redirect == nil || s.Redirect.Addr != ":80" || cfg.Server.Listen != ":443" {
		t.Fatalf("redirect = %+v, listen %s", s.Redirect, cfg.Server.Listen)
	}
	if fi, err := os.Stat(filepath.Join(cfg.DataDir, "acme")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("cache dir: %v %v", fi, err)
	}
	var alpn bool
	for _, p := range s.TLSConfig.NextProtos {
		alpn = alpn || p == "acme-tls/1"
	}
	if !alpn {
		t.Fatalf("NextProtos %v lack acme-tls/1 (TLS-ALPN-01)", s.TLSConfig.NextProtos)
	}
	// Other host names are refused before any ACME request.
	if _, err := s.TLSConfig.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example.test"}); err == nil {
		t.Fatal("certificate requested for a host other than the url's")
	}
	// The redirect listener redirects normal requests; challenge paths are autocert's.
	rec := httptest.NewRecorder()
	s.Redirect.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://telltale.example.test/login", nil))
	if rec.Code != http.StatusPermanentRedirect && rec.Code != http.StatusFound {
		t.Fatalf("redirect listener: %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "https://telltale.example.test/login" {
		t.Fatalf("Location %q", loc)
	}
	if _, err := CachedCertificate(cfg.ACMECacheDir(), "telltale.example.test"); !os.IsNotExist(err) {
		t.Fatalf("cached certificate before any issue: %v", err)
	}
}

func TestOffHasNoTLS(t *testing.T) {
	cfg := load(t, t.TempDir(), "url: http://localhost:7419\n")
	s, err := New(cfg, nil)
	if err != nil || s.Enabled() || s.Redirect != nil {
		t.Fatalf("off: %+v %v", s, err)
	}
}

func TestLoadLeaf(t *testing.T) {
	dir := t.TempDir()
	cert, _ := selfSigned(t, dir, "telltale.example.test", 7)
	leaf, err := LoadLeaf(cert)
	if err != nil || leaf.SerialNumber.Int64() != 7 {
		t.Fatalf("leaf %v err %v", leaf, err)
	}
}
