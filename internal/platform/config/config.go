// Package config loads Telltale's configuration from one YAML file, telltale.yml.
//
// Rules (D19): the file is the only source of configuration. It is read from next to the
// binary unless `--config <path>` names another file; environment variables and other command
// line flags are never read. Unknown keys are an error, so a typo fails at startup instead of
// being ignored.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// DefaultPort is used when tls is off and server.listen is not set. 7419 is unregistered with IANA and
// clear of common dev and infrastructure ports (3000, 5173, 8000, 8080, 9000, 9090, …).
const DefaultPort = "7419"

// FileName is the default config file name, looked up next to the binary.
const FileName = "telltale.yml"

// TLS modes.
const (
	TLSAuto   = "auto"   // Let's Encrypt certificates for the URL's host, obtained and renewed by Telltale
	TLSManual = "manual" // certificate and key files you provide
	TLSOff    = "off"    // plain HTTP, behind a reverse proxy that terminates TLS
)

// Config is the whole of Telltale's configuration.
type Config struct {
	// URL is the public base URL people and SDKs use, e.g. https://telltale.example.com.
	// DSNs, links in notifications, the MCP URL, cookies and CORS for the UI/API derive from it.
	URL      string   `yaml:"url"`
	DataDir  string   `yaml:"data_dir"`
	Server   Server   `yaml:"server"`
	Database Database `yaml:"database"`
	// Sections owned by their feature tasks; each lives in its own file of this package.
	Ingest     Ingest     `yaml:"ingest"`     // ingest.go (task 3.7 wiring; spec section 11)
	Privacy    Privacy    `yaml:"privacy"`    // privacy.go (task 3.8, D26)
	Compliance Compliance `yaml:"compliance"` // compliance.go (task 3.8, D26)
	Auth       Auth       `yaml:"auth"`       // auth.go (tasks 5.1, 5.8, 5.9; D24, D29)
	// notifications.go (Phase 8; D13, D15, D25)
	Notifications Notifications `yaml:"notifications"`
	Monitors      Monitors      `yaml:"monitors"` // monitors.go (Phase 9)
	Backup        Backup        `yaml:"backup"`   // backup.go (tasks 7.1, 7.2; D4, D26)
	// selfmon.go (task 7.6)
	SelfMonitoring SelfMonitoring `yaml:"self_monitoring"`
	// conformance.go: test-only live SDK conformance endpoints; never set in production.
	Conformance Conformance `yaml:"conformance"`

	path string
}

// Server holds the listener settings.
type Server struct {
	Listen string `yaml:"listen"`
	TLS    TLS    `yaml:"tls"` // tls.go (task 7.3)
	// TrustedProxies lists proxy addresses (CIDRs) whose X-Forwarded-* headers are believed.
	TrustedProxies []string `yaml:"trusted_proxies"`
	// PprofListen is a loopback address (127.0.0.1:6060, [::1]:6060, localhost:6060) for a separate listener
	// serving Go's runtime profiles (/debug/pprof/). Empty, the default, turns it off. For profiling only.
	PprofListen string `yaml:"pprof_listen"`
}

// Database tunes the SQLite database in data_dir (internal/platform/db). Every field has a
// default (DefaultDatabase), so the whole section is optional.
type Database struct {
	// ReadConnections is the size of the read-only connection pool. Writes always use one
	// separate writer connection (rule 6), so this only bounds concurrent reads.
	ReadConnections int `yaml:"read_connections"`
	// BusyTimeout is how long a connection waits for a lock held by another process (for
	// example `telltale migrate` or a backup) before failing with SQLITE_BUSY.
	BusyTimeout time.Duration `yaml:"busy_timeout"`
	// CacheSizeMiB is the page cache per connection, in MiB (PRAGMA cache_size).
	CacheSizeMiB int `yaml:"cache_size_mib"`
	// MmapSizeMiB is the memory-mapped I/O window, in MiB (PRAGMA mmap_size); 0 turns it off.
	// The mapping is shared through the OS page cache, so it is not multiplied per connection.
	MmapSizeMiB int `yaml:"mmap_size_mib"`
	// WALAutocheckpoint is the WAL size in pages after which the writer checkpoints
	// (PRAGMA wal_autocheckpoint); 0 turns automatic checkpoints off.
	WALAutocheckpoint int `yaml:"wal_autocheckpoint"`
}

// DefaultDatabase returns the database defaults: sized for a small VPS (about 80 MiB of page
// cache at most with the default pool) and SQLite's own checkpoint interval.
func DefaultDatabase() Database {
	return Database{
		ReadConnections:   4,
		BusyTimeout:       5 * time.Second,
		CacheSizeMiB:      16,
		MmapSizeMiB:       256,
		WALAutocheckpoint: 1000,
	}
}

func (d Database) validate() []error {
	var errs []error
	if d.ReadConnections < 1 || d.ReadConnections > 64 {
		errs = append(errs, fmt.Errorf("database.read_connections %d must be between 1 and 64", d.ReadConnections))
	}
	if d.BusyTimeout < time.Millisecond || d.BusyTimeout > time.Minute {
		errs = append(errs, fmt.Errorf("database.busy_timeout %s must be between 1ms and 1m", d.BusyTimeout))
	}
	if d.CacheSizeMiB < 1 || d.CacheSizeMiB > 4096 {
		errs = append(errs, fmt.Errorf("database.cache_size_mib %d must be between 1 and 4096", d.CacheSizeMiB))
	}
	if d.MmapSizeMiB < 0 || d.MmapSizeMiB > 65536 {
		errs = append(errs, fmt.Errorf("database.mmap_size_mib %d must be between 0 (off) and 65536", d.MmapSizeMiB))
	}
	if d.WALAutocheckpoint < 0 || d.WALAutocheckpoint > 1_000_000 {
		errs = append(errs, fmt.Errorf("database.wal_autocheckpoint %d must be between 0 (off) and 1000000", d.WALAutocheckpoint))
	}
	return errs
}

// DefaultPath returns telltale.yml next to the running binary.
func DefaultPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find binary location: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("find binary location: %w", err)
	}
	return filepath.Join(filepath.Dir(exe), FileName), nil
}

// Load reads, defaults and validates the config file at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("config file %s not found (copy telltale.example.yml there, or pass --config <path>)", path)
		}
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.path = path
	if !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Join(filepath.Dir(path), cfg.DataDir)
	}
	return cfg, nil
}

// Parse decodes YAML strictly, applies defaults and validates.
func Parse(raw []byte) (*Config, error) {
	// Defaults that have a meaningful zero (mmap_size_mib: 0, wal_autocheckpoint: 0) are set
	// before decoding, so a value written in the file always wins over the default.
	cfg := &Config{Database: DefaultDatabase(), Notifications: defaultNotifications(), Backup: DefaultBackup(), SelfMonitoring: DefaultSelfMonitoring()}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	c.Compliance.applyDefaults() // first: the mode supplies the privacy defaults (D29, D30)
	c.Ingest.applyDefaults()
	c.Privacy.applyDefaults(c.Compliance.Mode)
	c.Auth.applyDefaults(c.Compliance.Mode)
	c.Notifications.applyDefaults()
	c.Monitors.applyDefaults()
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	c.Backup.applyDefaults()
	c.Server.TLS.applyDefaults()
	if c.Server.Listen == "" {
		if c.Server.TLS.Mode == TLSOff {
			c.Server.Listen = ":" + DefaultPort
		} else {
			c.Server.Listen = ":443"
		}
	}
}

// Validate reports every problem at once, so one restart fixes them all.
func (c *Config) Validate() error {
	var errs []error
	u, err := url.Parse(c.URL)
	switch {
	case c.URL == "":
		errs = append(errs, errors.New("url is required, e.g. url: https://telltale.example.com"))
	case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		errs = append(errs, fmt.Errorf("url %q must be an absolute http(s) URL", c.URL))
	case u.Path != "" && u.Path != "/":
		errs = append(errs, fmt.Errorf("url %q must not have a path; Telltale is served from the root", c.URL))
	}

	if err != nil || u.Host == "" {
		u = nil
	}
	errs = append(errs, c.validateTLS(u)...)
	errs = append(errs, c.Server.validatePprof()...)
	errs = append(errs, c.Database.validate()...)
	errs = append(errs, c.Ingest.validate()...)
	errs = append(errs, c.Privacy.validate()...)
	errs = append(errs, c.Auth.validate()...)
	errs = append(errs, c.Notifications.validate()...)
	errs = append(errs, c.Monitors.validate()...)
	errs = append(errs, c.Backup.validate()...)
	errs = append(errs, c.SelfMonitoring.validate()...)
	errs = append(errs, c.Conformance.validate(c.Server.Listen)...)
	errs = append(errs, c.validateCompliance()...) // floors may look at every section
	c.noteAuthCustomised()                         // after validateCompliance, which resets Customised
	c.noteBackupCustomised()
	return errors.Join(errs...)
}

// validatePprof allows only a loopback host with a port: profiles reveal internals and are never public.
func (s Server) validatePprof() []error {
	if s.PprofListen == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(s.PprofListen)
	if err == nil && port == "" {
		err = errors.New("missing port")
	}
	if err == nil {
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			err = errors.New("host must be 127.0.0.1, ::1 or localhost")
		}
	}
	if err != nil {
		return []error{fmt.Errorf("server.pprof_listen %q: %v (a loopback address such as 127.0.0.1:6060, or empty for off)", s.PprofListen, err)}
	}
	return nil
}

// BaseURL returns URL without a trailing slash, for building absolute links.
func (c *Config) BaseURL() string { return strings.TrimRight(c.URL, "/") }

// Path is the file the config was loaded from (empty when built with Parse).
func (c *Config) Path() string { return c.path }
