package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTLSDefaultsAndValidation(t *testing.T) {
	cfg, err := Parse([]byte("url: https://telltale.example.com\nserver: {tls: {mode: auto}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	tl := cfg.Server.TLS
	if cfg.Server.Listen != ":443" || tl.RedirectListen != DefaultRedirectListen || tl.ACMEDirectory != LetsEncryptURL {
		t.Fatalf("auto defaults: listen %s, %+v", cfg.Server.Listen, tl)
	}
	if got := cfg.ACMECacheDir(); got != filepath.Join("data", "acme") {
		t.Fatalf("cache dir %s", got)
	}
	cfg, _ = Parse([]byte("url: https://telltale.example.com\nserver: {tls: {mode: auto, redirect_listen: \"off\"}}\n"))
	if cfg.Server.TLS.RedirectListen != "" {
		t.Fatalf("redirect off: %q", cfg.Server.TLS.RedirectListen)
	}
	cfg, _ = Parse([]byte("url: http://localhost:7419\n"))
	if cfg.Server.TLS.Mode != TLSOff || cfg.Server.TLS.RedirectListen != "" || cfg.Server.Listen != ":7419" {
		t.Fatalf("off defaults: %+v", cfg.Server)
	}

	bad := map[string][2]string{
		"auto with http url":   {"url: http://telltale.example.com\nserver: {tls: {mode: auto}}", "https:// url"},
		"auto with ip":         {"url: https://203.0.113.7\nserver: {tls: {mode: auto}}", "IP address"},
		"auto with localhost":  {"url: https://localhost\nserver: {tls: {mode: auto}}", "public domain"},
		"auto bad email":       {"url: https://t.example.com\nserver: {tls: {mode: auto, email: nobody}}", "server.tls.email"},
		"auto bad directory":   {"url: https://t.example.com\nserver: {tls: {mode: auto, acme_directory: 'http://ca.example.com'}}", "acme_directory"},
		"manual without files": {"url: https://t.example.com\nserver: {tls: {mode: manual}}", "cert_file"},
		"unknown mode":         {"url: https://t.example.com\nserver: {tls: {mode: maybe}}", "must be one of"},
		"redirect with off":    {"url: https://t.example.com\nserver: {tls: {mode: \"off\", redirect_listen: ':80'}}", "redirect_listen needs"},
		"redirect same port":   {"url: https://t.example.com\nserver: {listen: ':443', tls: {mode: auto, redirect_listen: ':443'}}", "must differ"},
		"redirect bad addr":    {"url: https://t.example.com\nserver: {tls: {mode: auto, redirect_listen: '80'}}", "host:port"},
	}
	for name, c := range bad {
		_, err := Parse([]byte(c[0] + "\n"))
		if err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, c[1])
		}
	}
}

func TestTLSPathsRelativeToConfig(t *testing.T) {
	cfg, err := Parse([]byte("url: https://t.example.com\nserver: {tls: {mode: manual, cert_file: tls.crt, key_file: /etc/telltale/tls.key}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.path = "/etc/telltale/telltale.yml"
	if cfg.TLSCertFile() != "/etc/telltale/tls.crt" || cfg.TLSKeyFile() != "/etc/telltale/tls.key" || cfg.URLHost() != "t.example.com" {
		t.Fatalf("%s %s %s", cfg.TLSCertFile(), cfg.TLSKeyFile(), cfg.URLHost())
	}
}
