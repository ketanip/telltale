package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
)

// TLS chooses how HTTPS is handled (`server.tls`, D19).
type TLS struct {
	// Mode is auto, manual or off (the default).
	Mode string `yaml:"mode"`
	// Email is the contact address Let's Encrypt uses for expiry notices (auto).
	Email string `yaml:"email"`
	// CertFile and KeyFile are PEM files (manual). Telltale re-reads them on SIGHUP (systemctl reload) and when
	// they change on disk, so a renewed certificate is picked up without a restart. Relative paths are
	// relative to telltale.yml.
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	// RedirectListen is a plain-HTTP listener that redirects to the url. In auto it also answers Let's
	// Encrypt's HTTP-01 challenge; default ":80" in auto, none otherwise. "off" turns it off (auto then relies
	// on the TLS-ALPN-01 challenge on the HTTPS port).
	RedirectListen string `yaml:"redirect_listen"`
	// CacheDir holds the certificates and the account key obtained in auto (default data_dir/acme). Keep it:
	// Let's Encrypt limits how often the same certificate can be issued.
	CacheDir string `yaml:"cache_dir"`
	// ACMEDirectory is the ACME server (auto). Default Let's Encrypt production. Use the staging URL
	// https://acme-staging-v02.api.letsencrypt.org/directory while testing, or a private ACME CA.
	ACMEDirectory string `yaml:"acme_directory"`
}

// LetsEncryptURL is the production Let's Encrypt ACME directory.
const LetsEncryptURL = "https://acme-v02.api.letsencrypt.org/directory"

// DefaultRedirectListen is the redirect/HTTP-01 listener in auto mode.
const DefaultRedirectListen = ":80"

// ACMECacheDirName is the default auto-TLS cache folder inside data_dir.
const ACMECacheDirName = "acme"

func (t *TLS) applyDefaults() {
	t.Mode = strings.ToLower(strings.TrimSpace(t.Mode))
	if t.Mode == "" {
		t.Mode = TLSOff
	}
	t.RedirectListen = strings.TrimSpace(t.RedirectListen)
	if t.RedirectListen == "" && t.Mode == TLSAuto {
		t.RedirectListen = DefaultRedirectListen
	}
	if strings.EqualFold(t.RedirectListen, "off") {
		t.RedirectListen = ""
	}
	if t.ACMEDirectory == "" {
		t.ACMEDirectory = LetsEncryptURL
	}
}

// validateTLS checks server.tls against the parsed url (u is nil when the url is invalid).
func (c *Config) validateTLS(u *url.URL) []error {
	t := c.Server.TLS
	var errs []error
	switch t.Mode {
	case TLSOff:
	case TLSAuto:
		if u != nil && u.Scheme != "https" {
			errs = append(errs, errors.New("server.tls.mode auto needs an https:// url"))
		}
		if u != nil {
			host := u.Hostname()
			switch {
			case net.ParseIP(host) != nil:
				errs = append(errs, fmt.Errorf("server.tls.mode auto needs a domain name in url, not the IP address %s (Let's Encrypt does not issue certificates for IPs; use manual or off)", host))
			case host == "localhost" || !strings.Contains(host, "."):
				errs = append(errs, fmt.Errorf("server.tls.mode auto needs a public domain name in url, not %q", host))
			}
		}
		if t.Email != "" && !strings.Contains(t.Email, "@") {
			errs = append(errs, fmt.Errorf("server.tls.email %q is not an e-mail address", t.Email))
		}
		if d, err := url.Parse(t.ACMEDirectory); err != nil || d.Scheme != "https" || d.Host == "" {
			errs = append(errs, fmt.Errorf("server.tls.acme_directory %q must be an https:// URL", t.ACMEDirectory))
		}
	case TLSManual:
		if t.CertFile == "" || t.KeyFile == "" {
			errs = append(errs, errors.New("server.tls.mode manual needs server.tls.cert_file and server.tls.key_file"))
		}
	default:
		errs = append(errs, fmt.Errorf("server.tls.mode %q must be one of: auto, manual, off", t.Mode))
	}
	if t.RedirectListen != "" {
		if _, _, err := net.SplitHostPort(t.RedirectListen); err != nil {
			errs = append(errs, fmt.Errorf("server.tls.redirect_listen %q must be host:port or :port", t.RedirectListen))
		}
		if t.RedirectListen == c.Server.Listen {
			errs = append(errs, fmt.Errorf("server.tls.redirect_listen %q must differ from server.listen", t.RedirectListen))
		}
		if t.Mode == TLSOff {
			errs = append(errs, errors.New("server.tls.redirect_listen needs server.tls.mode auto or manual"))
		}
	}
	return errs
}

// TLSCertFile and TLSKeyFile are server.tls.cert_file/key_file resolved against the folder of telltale.yml.
func (c *Config) TLSCertFile() string { return c.ResolvePath(c.Server.TLS.CertFile) }

// TLSKeyFile: see TLSCertFile.
func (c *Config) TLSKeyFile() string { return c.ResolvePath(c.Server.TLS.KeyFile) }

// ACMECacheDir is server.tls.cache_dir resolved, or data_dir/acme.
func (c *Config) ACMECacheDir() string {
	if c.Server.TLS.CacheDir == "" {
		return filepath.Join(c.DataDir, ACMECacheDirName)
	}
	return c.ResolvePath(c.Server.TLS.CacheDir)
}

// URLHost is the host name of url (no port), the name certificates are for.
func (c *Config) URLHost() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
