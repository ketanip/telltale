package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ketanip/telltale/internal/app"
	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/tlsx"
)

// Doctor result levels.
const (
	docOK   = "ok"
	docInfo = "info"
	docWarn = "WARN"
	docFail = "FAIL"
)

type finding struct{ level, area, msg string }

type doctorReport struct {
	out      io.Writer
	findings []finding
}

func (r *doctorReport) add(level, area, format string, a ...any) {
	f := finding{level, area, fmt.Sprintf(format, a...)}
	r.findings = append(r.findings, f)
	fmt.Fprintf(r.out, "%-4s  %-11s %s\n", f.level, f.area, f.msg)
}

func (r *doctorReport) count(level string) int {
	n := 0
	for _, f := range r.findings {
		if f.level == level {
			n++
		}
	}
	return n
}

// doctor runs `telltale doctor`: read-only checks of everything an operator can get wrong. It exits non-zero
// when a check fails; warnings are worth reading but do not stop the server.
func doctor(args []string, out io.Writer) error {
	fl := flag.NewFlagSet("doctor", flag.ExitOnError)
	path := fl.String("config", "", "path to telltale.yml (default: next to the binary)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %v", fl.Args())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r := &doctorReport{out: out}
	runDoctor(ctx, r, *path)
	fails, warns := r.count(docFail), r.count(docWarn)
	fmt.Fprintf(out, "\n%d failed, %d warning(s)\n", fails, warns)
	if fails > 0 {
		return fmt.Errorf("doctor found %d problem(s)", fails)
	}
	return nil
}

func runDoctor(ctx context.Context, r *doctorReport, path string) {
	if path == "" {
		p, err := config.DefaultPath()
		if err != nil {
			r.add(docFail, "config", "%v", err)
			return
		}
		path = p
	}
	cfg, err := config.Load(path)
	if err != nil {
		r.add(docFail, "config", "%v", err)
		return
	}
	r.add(docOK, "config", "%s is valid; url %s", path, cfg.BaseURL())
	checkSecretFile(r, "config", path, "file", true)

	mode := cfg.Compliance.Mode
	if len(cfg.Compliance.Customised) == 0 {
		r.add(docInfo, "compliance", "mode %s", mode)
	} else {
		r.add(docInfo, "compliance", "mode %s (customised: %d)", mode, len(cfg.Compliance.Customised))
		for _, c := range cfg.Compliance.Customised {
			level := docInfo
			if strings.HasPrefix(c, "backup.encryption") {
				level = docWarn
			}
			r.add(level, "compliance", "customised %s", c)
		}
	}

	doctorDataDir(r, cfg)
	doctorDatabase(ctx, r, cfg)
	if p := cfg.AuthSecretKeyPath(); fileExists(p) {
		checkSecretFile(r, "secret key", p, "auth.secret_key_file", false)
	} else {
		r.add(docInfo, "secret key", "%s does not exist yet; the server creates it (0600) on first start", p)
	}
	doctorBackups(ctx, r, cfg)
	doctorTLS(r, cfg)
	doctorClock(r)
	doctorPorts(r, cfg)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// checkSecretFile warns when a file holding secrets is readable by others (group too, unless groupOK: the
// systemd layout is root:telltale 0640 for telltale.yml).
func checkSecretFile(r *doctorReport, area, path, what string, groupOK bool) {
	fi, err := os.Stat(path)
	if err != nil {
		r.add(docFail, area, "%s %s: %v", what, path, err)
		return
	}
	perm := fi.Mode().Perm()
	mask := fs.FileMode(0o077)
	if groupOK {
		mask = 0o007
	}
	if perm&mask != 0 {
		r.add(docWarn, area, "%s %s has mode %04o: it may hold secrets, make it readable only by the service (chmod %04o)", what, path, perm, perm&^mask)
		return
	}
	r.add(docOK, area, "%s %s has mode %04o", what, path, perm)
}

func doctorDataDir(r *doctorReport, cfg *config.Config) {
	dir := cfg.DataDir
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.add(docWarn, "data dir", "%s does not exist yet; `telltale migrate` creates it (0700)", dir)
		return
	case err != nil:
		r.add(docFail, "data dir", "%s: %v", dir, err)
		return
	case !fi.IsDir():
		r.add(docFail, "data dir", "%s is not a directory", dir)
		return
	}
	probe, err := os.CreateTemp(dir, ".doctor-*")
	if err != nil {
		r.add(docFail, "data dir", "%s is not writable by this user: %v", dir, err)
	} else {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		r.add(docOK, "data dir", "%s is writable", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		r.add(docWarn, "data dir", "%s has mode %04o; 0700 keeps the database private to the service", dir, fi.Mode().Perm())
	}
	if fsType, network := networkFS(dir); network {
		r.add(docFail, "data dir", "%s is on a network file system (%s): SQLite needs a local disk", dir, fsType)
	}
	if free, total, ok := diskSpace(dir); ok {
		gib := float64(free) / (1 << 30)
		pct := 100 * float64(free) / float64(total)
		switch {
		case free < 200<<20:
			r.add(docFail, "disk", "%.2f GiB free (%.0f%%) on %s: writes will fail soon", gib, pct, dir)
		case free < 2<<30 || pct < 10:
			r.add(docWarn, "disk", "%.1f GiB free (%.0f%%) on %s", gib, pct, dir)
		default:
			r.add(docOK, "disk", "%.1f GiB free (%.0f%%) on %s", gib, pct, dir)
		}
	}
}

func doctorDatabase(ctx context.Context, r *doctorReport, cfg *config.Config) {
	live := livePath(cfg)
	if !fileExists(live) {
		r.add(docWarn, "database", "%s does not exist yet: run `telltale migrate`", live)
		return
	}
	d, err := app.OpenDB(ctx, cfg)
	if err != nil {
		r.add(docFail, "database", "open %s: %v", live, err)
		return
	}
	defer func() { _ = d.Close() }()
	if err := d.Ping(ctx); err != nil {
		r.add(docFail, "database", "%v", err)
		return
	}
	todo, err := d.Pending(ctx)
	switch {
	case err != nil:
		r.add(docFail, "database", "migrations: %v", err)
	case len(todo) > 0:
		r.add(docFail, "database", "%d pending migration(s): back up, then run `telltale migrate` (serve refuses to start)", len(todo))
	default:
		v, _ := d.Version(ctx)
		r.add(docOK, "database", "%s opens, schema version %04d, no pending migrations", live, v)
	}
}

func doctorBackups(ctx context.Context, r *doctorReport, cfg *config.Config) {
	b := cfg.Backup
	if !b.Enabled() {
		r.add(docWarn, "backups", "not configured: a lost disk loses everything (set backup.replica; see Backups in the README)")
		return
	}
	o, err := backup.FromConfig(cfg)
	if err != nil {
		r.add(docFail, "backups", "%v", err)
		return
	}
	r.add(docOK, "backups", "replica %s, snapshot every %s, kept %s", o.Describe(), b.SnapshotInterval, b.Retention)
	if f := b.Encryption.KeyFile; f != "" {
		checkSecretFile(r, "backups", cfg.ResolvePath(f), "backup.encryption.key_file", true)
	}
	for name, f := range map[string]string{"backup.s3.access_key_id_file": b.S3.AccessKeyIDFile, "backup.s3.secret_access_key_file": b.S3.SecretAccessKeyFile} {
		if f != "" && b.Replica == config.ReplicaS3 {
			checkSecretFile(r, "backups", cfg.ResolvePath(f), name, true)
		}
	}
	if !b.Encrypted() {
		mf, _ := config.ComplianceFloors(cfg.Compliance.Mode)
		if mf.BackupEncryptionRequired {
			r.add(docWarn, "backups", "not encrypted, but compliance mode %s defaults to encrypted backups (backup.encryption.key_file)", cfg.Compliance.Mode)
		} else {
			r.add(docInfo, "backups", "not encrypted (backup.encryption.key_file encrypts them before they leave the server)")
		}
	}
	if b.VerifyInterval == 0 {
		r.add(docInfo, "backups", "periodic verification is off (backup.verify_interval); run `telltale backup verify` now and then")
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	st, err := backup.ReplicaStatus(sctx, o, livePath(cfg))
	if err != nil {
		r.add(docFail, "backups", "cannot read the replica: %v", err)
		return
	}
	if st.LastReplicated.IsZero() {
		r.add(docWarn, "backups", "the replica is empty: backups start with `telltale serve` (or run `telltale backup now`)")
		return
	}
	r.add(docOK, "backups", "last change replicated %s ago; restore window from %s", ago(st.LastReplicated), ts(st.OldestRestorable))
	if st.Snapshots == 0 {
		r.add(docWarn, "backups", "no snapshot on the replica yet")
	} else if age := time.Since(st.LatestSnapshot); age > 2*b.SnapshotInterval+time.Hour {
		r.add(docWarn, "backups", "latest snapshot is %s old (snapshot_interval %s): is the server running?", age.Round(time.Minute), b.SnapshotInterval)
	}
	if st.LocalTXID > st.ReplicaTXID {
		r.add(docWarn, "backups", "the replica is %d transaction(s) behind this server", st.LocalTXID-st.ReplicaTXID)
	}
}

func doctorTLS(r *doctorReport, cfg *config.Config) {
	host := cfg.URLHost()
	check := func(where string, notAfter time.Time, verify func(string) error, renewDays int) {
		left := time.Until(notAfter)
		switch {
		case left <= 0:
			r.add(docFail, "tls", "%s expired on %s", where, ts(notAfter))
		case left < time.Duration(renewDays)*24*time.Hour:
			r.add(docWarn, "tls", "%s expires in %s (%s)", where, left.Round(time.Hour), ts(notAfter))
		default:
			r.add(docOK, "tls", "%s valid until %s", where, ts(notAfter))
		}
		if err := verify(host); err != nil {
			r.add(docFail, "tls", "%s does not cover %s: %v", where, host, err)
		}
	}
	switch cfg.Server.TLS.Mode {
	case config.TLSOff:
		if strings.HasPrefix(cfg.URL, "https://") {
			r.add(docInfo, "tls", "off: a reverse proxy must terminate HTTPS for %s (list it in server.trusted_proxies)", host)
		} else {
			r.add(docInfo, "tls", "off, url is plain http (fine for local use only)")
		}
	case config.TLSManual:
		leaf, err := tlsx.LoadLeaf(cfg.TLSCertFile())
		if err != nil {
			r.add(docFail, "tls", "manual certificate: %v", err)
			return
		}
		check("certificate "+cfg.TLSCertFile(), leaf.NotAfter, leaf.VerifyHostname, 14)
		if fileExists(cfg.TLSKeyFile()) {
			checkSecretFile(r, "tls", cfg.TLSKeyFile(), "server.tls.key_file", true)
		} else {
			r.add(docFail, "tls", "server.tls.key_file %s does not exist", cfg.TLSKeyFile())
		}
	case config.TLSAuto:
		leaf, err := tlsx.CachedCertificate(cfg.ACMECacheDir(), host)
		if errors.Is(err, os.ErrNotExist) {
			r.add(docInfo, "tls", "auto: no certificate yet; it is obtained on the first HTTPS request to %s (ports 80 and 443 must be reachable from the internet)", host)
			return
		}
		if err != nil {
			r.add(docWarn, "tls", "auto: cached certificate in %s: %v", cfg.ACMECacheDir(), err)
			return
		}
		check("Let's Encrypt certificate", leaf.NotAfter, leaf.VerifyHostname, 7) // autocert renews 30 days ahead
	}
}

func doctorClock(r *doctorReport) {
	now := time.Now()
	if now.Year() < 2026 {
		r.add(docFail, "clock", "the system clock says %s: set the time (certificates, sessions and backups depend on it)", ts(now))
		return
	}
	if runtime.GOOS == "linux" {
		if fileExists("/run/systemd/timesync/synchronized") {
			r.add(docOK, "clock", "%s, synchronised by systemd-timesyncd", ts(now))
			return
		}
		r.add(docWarn, "clock", "%s; cannot confirm time synchronisation (enable systemd-timesyncd or chrony: `timedatectl set-ntp true`)", ts(now))
		return
	}
	r.add(docInfo, "clock", "%s (make sure the host synchronises its time)", ts(now))
}

func doctorPorts(r *doctorReport, cfg *config.Config) {
	running := backup.Holder(cfg.DataDir) > 0
	try := func(what, addr string) {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			_ = ln.Close()
			r.add(docOK, "port", "%s %s is free", what, addr)
			return
		}
		switch {
		case errors.Is(err, syscall.EADDRINUSE) && running:
			r.add(docOK, "port", "%s %s is in use by the running server", what, addr)
		case errors.Is(err, syscall.EADDRINUSE):
			r.add(docWarn, "port", "%s %s is in use (by telltale serve? otherwise another program holds it)", what, addr)
		case errors.Is(err, syscall.EACCES):
			r.add(docWarn, "port", "%s %s needs privileges: run under systemd with AmbientCapabilities=CAP_NET_BIND_SERVICE (deploy/telltale.service)", what, addr)
		default:
			r.add(docFail, "port", "%s %s: %v", what, addr, err)
		}
	}
	try("server.listen", cfg.Server.Listen)
	if a := cfg.Server.TLS.RedirectListen; a != "" {
		try("server.tls.redirect_listen", a)
	}
}
