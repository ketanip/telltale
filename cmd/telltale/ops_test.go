package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ketanip/telltale/internal/app"
	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/platform/config"
)

func TestInitWritesAValidConfig(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "telltale.yml")
	answers := strings.Join([]string{
		"telltale.example.com", // url → https
		"",                     // tls: default auto
		"ops@example.com",      // email
		"",                     // data dir: default
		"gdpr",                 // compliance
		"s3",                   // backups
		"made-up-bucket",       // bucket
		"",                     // path: default
		"https://s3.example.test",
		"",            // region: default with endpoint
		"MADEUPKEYID", // access key
		"made-up-secret",
		"", // encrypt: default yes
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := initConfig([]string{"--config", target}, strings.NewReader(answers), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	fi, err := os.Stat(target)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v %v", fi, err)
	}
	cfg, err := config.Load(target)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URL != "https://telltale.example.com" || cfg.Server.TLS.Mode != config.TLSAuto || cfg.Server.TLS.Email != "ops@example.com" ||
		cfg.Compliance.Mode != config.ModeGDPR || cfg.Backup.Replica != config.ReplicaS3 || cfg.Backup.S3.Region != config.DefaultS3Region ||
		!cfg.Backup.Encrypted() {
		t.Fatalf("config = %+v", cfg)
	}
	o, err := backup.FromConfig(cfg)
	if err != nil || len(o.Key) != 32 {
		t.Fatalf("backup options: %v", err)
	}
	if kfi, err := os.Stat(filepath.Join(dir, "backup.key")); err != nil || kfi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", kfi, err)
	}

	// It never replaces an existing file without --force.
	if err := initConfig([]string{"--config", target}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second init: %v", err)
	}
}

func TestInitDefaultsForLocalUse(t *testing.T) {
	target := filepath.Join(t.TempDir(), "telltale.yml")
	var out bytes.Buffer
	// End of input right away: every default (localhost, tls off, backups s3 needs a bucket, so choose none).
	if err := initConfig([]string{"--config", target}, strings.NewReader("\n\n\n\nnone\n"), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	cfg, err := config.Load(target)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.URL != "http://localhost:7419" || cfg.Server.TLS.Mode != config.TLSOff || cfg.Backup.Enabled() {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"telltale.example.com":          "https://telltale.example.com",
		"https://telltale.example.com/": "https://telltale.example.com",
		"localhost":                     "http://localhost:7419",
		"localhost:9000":                "http://localhost:9000",
		"192.0.2.10":                    "http://192.0.2.10:7419",
		"http://192.0.2.10:7419":        "http://192.0.2.10:7419",
	} {
		got, err := normalizeURL(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := normalizeURL("https://telltale.example.com/sub"); err == nil {
		t.Error("a path was accepted")
	}
}

func TestDoctor(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	yml := filepath.Join(root, "telltale.yml")
	keyFile := filepath.Join(root, "backup.key")
	var out bytes.Buffer
	if err := genKey(keyFile, &out); err != nil {
		t.Fatal(err)
	}
	if err := genKey(keyFile, &out); err == nil {
		t.Fatal("genkey overwrote a key file")
	}
	write := func(body string, mode os.FileMode) {
		if err := os.WriteFile(yml, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(yml, mode)
	}
	base := "url: http://localhost:7419\nserver: {listen: \"127.0.0.1:0\"}\ncompliance: {mode: gdpr}\n"
	write(base+"backup: {replica: file, file: {path: "+filepath.Join(root, "replica")+"}, encryption: {key_file: backup.key}}\n", 0o644)

	cfg, err := config.Load(yml)
	if err != nil {
		t.Fatal(err)
	}
	d, err := app.OpenDB(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	o, _ := backup.FromConfig(cfg)
	if _, err := backup.BackupNow(ctx, o, livePath(cfg), slog.Default()); err != nil {
		t.Fatal(err)
	}

	run := func() (*doctorReport, string) {
		var b bytes.Buffer
		r := &doctorReport{out: &b}
		runDoctor(ctx, r, yml)
		return r, b.String()
	}
	r, text := run()
	if r.count(docFail) != 0 {
		t.Fatalf("failures:\n%s", text)
	}
	for _, want := range []string{"is valid", "no pending migrations", "(encrypted)", "last change replicated", "mode gdpr"} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "WARN  config") { // 0644 config: world-readable
		t.Errorf("world-readable config not warned:\n%s", text)
	}

	// Unencrypted backups in gdpr: customised and warned.
	write(base+"backup: {replica: file, file: {path: "+filepath.Join(root, "replica2")+"}}\n", 0o600)
	r, text = run()
	if !strings.Contains(text, "customised backup.encryption: off") || !strings.Contains(text, "defaults to encrypted backups") {
		t.Errorf("unencrypted backups in gdpr not warned:\n%s", text)
	}
	if r.count(docFail) != 0 {
		t.Errorf("failures:\n%s", text)
	}

	// No backups at all, and a broken manual certificate.
	write("url: https://t.example.com\nserver: {listen: \"127.0.0.1:0\", tls: {mode: manual, cert_file: none.crt, key_file: none.key}}\n", 0o600)
	r, text = run()
	if !strings.Contains(text, "backups     not configured") || r.count(docFail) == 0 {
		t.Errorf("missing backup warning or certificate failure:\n%s", text)
	}

	// An invalid file fails at once.
	write("url: nope\n", 0o600)
	if r, _ = run(); r.count(docFail) != 1 {
		t.Errorf("invalid config: %d failures", r.count(docFail))
	}
}
