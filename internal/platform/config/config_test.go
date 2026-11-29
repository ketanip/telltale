package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAppliesDefaults(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.TLS.Mode != TLSOff || cfg.Server.Listen != ":7419" || cfg.DataDir != "data" {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
}

func TestParseTLSAutoDefaultsTo443(t *testing.T) {
	cfg, err := Parse([]byte("url: https://telltale.example.com\nserver:\n  tls:\n    mode: auto\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Server.Listen != ":443" {
		t.Fatalf("listen = %q", cfg.Server.Listen)
	}
	if cfg.BaseURL() != "https://telltale.example.com" {
		t.Fatalf("BaseURL = %q", cfg.BaseURL())
	}
}

func TestParseRejectsUnknownKeys(t *testing.T) {
	_, err := Parse([]byte("url: http://localhost\nservr:\n  listen: :1\n"))
	if err == nil || !strings.Contains(err.Error(), "servr") {
		t.Fatalf("err = %v, want unknown key error", err)
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want []string
	}{
		"missing url":     {"server: {}\n", []string{"url is required"}},
		"relative url":    {"url: telltale.example.com\n", []string{"absolute http(s) URL"}},
		"url with path":   {"url: https://example.com/telltale\n", []string{"must not have a path"}},
		"auto needs tls":  {"url: http://example.com\nserver: {tls: {mode: auto}}\n", []string{"needs an https:// url"}},
		"manual no files": {"url: https://example.com\nserver: {tls: {mode: manual}}\n", []string{"cert_file"}},
		"bad mode":        {"url: https://example.com\nserver: {tls: {mode: maybe}}\n", []string{"auto, manual, off"}},
		"two at once":     {"server: {tls: {mode: maybe}}\n", []string{"url is required", "auto, manual, off"}},
		"db pool zero":    {"url: https://example.com\ndatabase: {read_connections: 0}\n", []string{"database.read_connections 0"}},
		"db pool huge":    {"url: https://example.com\ndatabase: {read_connections: 1000}\n", []string{"database.read_connections 1000"}},
		"db busy":         {"url: https://example.com\ndatabase: {busy_timeout: 0s}\n", []string{"database.busy_timeout"}},
		"db cache":        {"url: https://example.com\ndatabase: {cache_size_mib: 0}\n", []string{"database.cache_size_mib"}},
		"db mmap":         {"url: https://example.com\ndatabase: {mmap_size_mib: -1}\n", []string{"database.mmap_size_mib"}},
		"db checkpoint":   {"url: https://example.com\ndatabase: {wal_autocheckpoint: -5}\n", []string{"database.wal_autocheckpoint"}},
		"pprof public":    {"url: https://example.com\nserver: {pprof_listen: \"0.0.0.0:6060\"}\n", []string{"server.pprof_listen"}},
		"pprof no port":   {"url: https://example.com\nserver: {pprof_listen: \"127.0.0.1\"}\n", []string{"server.pprof_listen"}},
		"db all at once": {
			"url: https://example.com\ndatabase: {read_connections: 0, cache_size_mib: 0}\n",
			[]string{"database.read_connections", "database.cache_size_mib"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err %q missing %q", err, w)
				}
			}
		})
	}
}

func TestPprofListenLoopbackOnly(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:6060", "[::1]:6060", "localhost:6060"} {
		cfg, err := Parse([]byte("url: https://example.com\nserver: {pprof_listen: \"" + addr + "\"}\n"))
		if err != nil || cfg.Server.PprofListen != addr {
			t.Errorf("%s: %v", addr, err)
		}
	}
	cfg, err := Parse([]byte("url: https://example.com\n"))
	if err != nil || cfg.Server.PprofListen != "" {
		t.Errorf("default must be off: %q %v", cfg.Server.PprofListen, err)
	}
}

func TestLoadResolvesDataDirNextToFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte("url: http://localhost:7419\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DataDir != filepath.Join(dir, "data") || cfg.Path() != path {
		t.Fatalf("DataDir = %q, Path = %q", cfg.DataDir, cfg.Path())
	}
}

func TestLoadMissingFileExplains(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), FileName))
	if err == nil || !strings.Contains(err.Error(), "--config") {
		t.Fatalf("err = %v", err)
	}
}

func TestExampleConfigIsValid(t *testing.T) {
	if _, err := Load(filepath.Join("..", "..", "..", "telltale.example.yml")); err != nil {
		t.Fatalf("telltale.example.yml must stay valid: %v", err)
	}
}

func TestDatabaseDefaults(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Database != DefaultDatabase() {
		t.Fatalf("Database = %+v, want defaults %+v", cfg.Database, DefaultDatabase())
	}
}

func TestDatabaseOverridesKeepOtherDefaults(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\ndatabase:\n  busy_timeout: 250ms\n  mmap_size_mib: 0\n  wal_autocheckpoint: 0\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	d := cfg.Database
	if d.BusyTimeout != 250*time.Millisecond || d.MmapSizeMiB != 0 || d.WALAutocheckpoint != 0 {
		t.Fatalf("overrides not applied: %+v", d)
	}
	if d.ReadConnections != DefaultDatabase().ReadConnections || d.CacheSizeMiB != DefaultDatabase().CacheSizeMiB {
		t.Fatalf("unset fields lost their defaults: %+v", d)
	}
}

func TestDatabaseRejectsUnknownKeys(t *testing.T) {
	_, err := Parse([]byte("url: http://localhost\ndatabase:\n  read_conns: 2\n"))
	if err == nil || !strings.Contains(err.Error(), "read_conns") {
		t.Fatalf("err = %v, want unknown key error", err)
	}
}
