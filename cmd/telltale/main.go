// Command telltale is the single Telltale binary: the server plus the ops commands that must
// work while the server is down (migrate, backup, restore, admin, doctor). Resource management
// (projects, issues, keys…) is done through the API, e.g. with Restish; `project create` is a
// temporary development bootstrap until that API exists.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ketanip/telltale/internal/app"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/modules/ops/selfmon"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/tlsx"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `telltale: Sentry-compatible error tracker

Usage:
  telltale serve [--config path]     run the server (refuses to start while migrations are pending)
  telltale migrate [--config path]   apply pending database migrations, printing each one
  telltale project create [--config path] --slug slug [--name name] [--platform platform]
                                     create a project with its default key and print its DSN
                                     (temporary, for development, until the management API)
  telltale admin reset-password [user] [--config path]
                                     give user (default admin) a new one-time password, printed
                                     once; forces a change at sign-in and signs out their sessions
  telltale init [--config path] [--force]
                                     answer a few questions and write telltale.yml (next to the
                                     binary unless --config names another file)
  telltale doctor [--config path]    check the config, files, database, disk, backups, TLS, clock, ports
  telltale backup status [--config path]
                                     show the backup replica: restore window, snapshots, lag
  telltale backup now [--config path]
                                     write a full snapshot now (asks the running server, or runs
                                     itself while the server is stopped)
  telltale backup verify [--config path]
                                     restore the latest backup to a temporary file, run PRAGMA
                                     integrity_check and compare row counts with the live database
  telltale backup genkey <file>      create a backup encryption key file (mode 0600)
  telltale restore --to <path> [--timestamp time] [--force] [--config path]
                                     restore the backup (latest, or as of an RFC 3339 time such as
                                     2026-11-29T14:05:00Z) into a new file; --force replaces an
                                     existing file, the live database only while the server is stopped
  telltale version                   print the version

All settings live in telltale.yml, read from next to the binary unless --config
names another file. Environment variables are not read.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "migrate":
		err = migrate(os.Args[2:])
	case "project":
		err = project(os.Args[2:])
	case "admin":
		err = admin(os.Args[2:])
	case "init":
		err = initConfig(os.Args[2:], os.Stdin, os.Stdout)
	case "doctor":
		err = doctor(os.Args[2:], os.Stdout)
	case "backup":
		err = backupCmd(os.Args[2:])
	case "restore":
		err = restoreCmd(os.Args[2:])
	case "version":
		fmt.Println(version)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("telltale failed", "err", err)
		os.Exit(1)
	}
}

func serve(args []string) error {
	cfg, err := loadConfig("serve", args)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.Default()
	// Self-reporting to a Sentry DSN only when self_monitoring.report_to_dsn is set (off by default: no telemetry).
	rep := selfmon.NewReporter(cfg.SelfMonitoring, version, log)
	if rep != nil {
		log = slog.New(rep.Handler(log.Handler()))
		slog.SetDefault(log)
	}
	defer rep.Recover()

	// TLS first: a bad certificate fails before the database is opened.
	tlsSetup, err := tlsx.New(cfg, log)
	if err != nil {
		return err
	}

	a, err := app.New(ctx, cfg, version, log)
	if err != nil {
		return err
	}
	shutdownCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), shutdownTimeout)
	}

	// Backups (Litestream) start once the database is open and migrated, and stop after Shutdown has drained the
	// batch writer, so their final sync carries the last accepted events.
	var bk *backup.Service
	if cfg.Backup.Enabled() {
		bk, err = startBackups(ctx, cfg, a.DB.Path(), log)
		if err != nil {
			sctx, cancel := shutdownCtx()
			defer cancel()
			return errors.Join(err, a.Shutdown(sctx))
		}
		a.Backup.Store(bk) // self-monitoring reads backup lag and verify results
	} else {
		log.Warn("backups are off: set backup.replica in telltale.yml (see Backups in the README)")
	}

	if tlsSetup.Enabled() {
		a.HTTP.TLSConfig = tlsSetup.TLSConfig
		go tlsSetup.Watch(ctx, certWatchInterval)
	}
	handleSignals(ctx, log, tlsSetup, bk)
	pprofSrv := startPprof(cfg.Server.PprofListen, log)

	errc := make(chan error, 2)
	go func() {
		log.Info("telltale listening", "addr", cfg.Server.Listen, "url", cfg.BaseURL(), "tls", cfg.Server.TLS.Mode, "config", cfg.Path(), "version", version)
		var err error
		if tlsSetup.Enabled() {
			err = a.HTTP.ListenAndServeTLS("", "") // certificates come from TLSConfig.GetCertificate
		} else {
			err = a.HTTP.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	if r := tlsSetup.Redirect; r != nil {
		go func() {
			log.Info("redirecting plain HTTP to the url", "addr", r.Addr, "acme_http_01", cfg.Server.TLS.Mode == config.TLSAuto)
			if err := r.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- fmt.Errorf("redirect listener %s: %w", r.Addr, err)
			}
		}()
	}

	var listenErr error
	select {
	case listenErr = <-errc:
	case <-ctx.Done():
		log.Info("shutting down")
	}
	sctx, cancel := shutdownCtx()
	defer cancel()
	var errs []error
	errs = append(errs, listenErr)
	if r := tlsSetup.Redirect; r != nil {
		errs = append(errs, r.Shutdown(sctx))
	}
	if pprofSrv != nil {
		errs = append(errs, pprofSrv.Shutdown(sctx))
	}
	errs = append(errs, a.Shutdown(sctx)) // HTTP, workers, batch writer drain, database close
	errs = append(errs, rep.Close(sctx))
	if bk != nil {
		errs = append(errs, bk.Close(sctx)) // final sync of everything the writer committed
	}
	return errors.Join(errs...)
}

// startBackups resolves backup.* and starts replication.
func startBackups(ctx context.Context, cfg *config.Config, dbPath string, log *slog.Logger) (*backup.Service, error) {
	opts, err := backup.FromConfig(cfg)
	if err != nil {
		return nil, err
	}
	bk, err := backup.New(opts, dbPath, log)
	if err != nil {
		return nil, err
	}
	if err := bk.Start(ctx); err != nil {
		return nil, err
	}
	return bk, nil
}

// shutdownTimeout bounds the whole graceful stop: requests in flight, the writer drain, the event bus, the
// final outcome flush and the final backup sync.
const shutdownTimeout = 30 * time.Second

// certWatchInterval is how often manual TLS certificate files are checked for changes.
const certWatchInterval = time.Minute

// migrate applies pending migrations and prints what ran. It is safe to run while serve is
// running (migrations take the write lock through busy_timeout), but take a backup first.
func migrate(args []string) error {
	cfg, err := loadConfig("migrate", args)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	d, err := app.OpenDB(ctx, cfg)
	if err != nil {
		return err
	}
	ran, err := d.Migrate(ctx)
	for _, m := range ran {
		fmt.Printf("applied %s\n", m.ID())
	}
	if err != nil {
		return errors.Join(err, d.Close())
	}
	v, err := d.Version(ctx)
	if err != nil {
		return errors.Join(err, d.Close())
	}
	if len(ran) == 0 {
		fmt.Printf("%s is up to date (schema version %04d)\n", d.Path(), v)
	} else {
		fmt.Printf("%s is now at schema version %04d\n", d.Path(), v)
	}
	return d.Close()
}

// project runs the project subcommands. Only `create` exists: a development bootstrap until the
// management API (Phase 5) manages projects.
func project(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return fmt.Errorf("usage: telltale project create [--config path] --slug slug [--name name] [--platform platform]")
	}
	fs := flag.NewFlagSet("project create", flag.ExitOnError)
	path := fs.String("config", "", "path to telltale.yml (default: next to the binary)")
	slug := fs.String("slug", "", "project slug: lowercase letters, digits and dashes (required)")
	name := fs.String("name", "", "display name (default: the slug)")
	platform := fs.String("platform", "other", "SDK platform, e.g. javascript, python, node")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %v", fs.Args())
	}
	if *slug == "" {
		return errors.New("--slug is required")
	}
	cfg, err := readConfig(*path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p, err := app.CreateProject(ctx, cfg, *slug, *name, *platform)
	if err != nil {
		return err
	}
	fmt.Printf("created project %s (id %d, platform %s)\n", p.Project.Slug, p.Project.ID, p.Project.Platform)
	fmt.Printf("DSN: %s\n", p.DSN)
	return nil
}

// admin runs the offline admin subcommands. Only `reset-password` exists (D24): it works while the server
// is stopped and is the way back in when the admin password is lost.
func admin(args []string) error {
	const use = "usage: telltale admin reset-password [user] [--config path]"
	if len(args) == 0 || args[0] != "reset-password" {
		return errors.New(use)
	}
	args = args[1:]
	user := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		user, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("admin reset-password", flag.ExitOnError)
	path := fs.String("config", "", "path to telltale.yml (default: next to the binary)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case fs.NArg() == 1 && user == "":
		user = fs.Arg(0)
	case fs.NArg() > 0:
		return errors.New(use)
	}
	cfg, err := readConfig(*path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d, err := app.OpenMigratedDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	key, _, err := identity.LoadOrCreateSecretKey(cfg.AuthSecretKeyPath())
	if err != nil {
		return err
	}
	keys, err := identity.NewKeys(key)
	if err != nil {
		return err
	}
	svc, err := identity.New(identity.Deps{DB: d, Keys: keys, Policy: identity.PolicyFromConfig(cfg.Auth), BaseURL: cfg.BaseURL()})
	if err != nil {
		return err
	}
	if user == "" {
		user = identity.BootstrapUsername
	}
	temp, err := svc.ResetPasswordOffline(ctx, user)
	if errors.Is(err, identity.ErrNotFound) {
		return fmt.Errorf("no user named %q", user)
	}
	if err != nil {
		return err
	}
	u, err := svc.GetUserByUsername(ctx, user)
	if err != nil {
		return err
	}
	fmt.Printf("New one-time password for %s: %s\n", u.Username, temp)
	fmt.Println("It is shown only now. Sign in with it and choose a new password; all sessions of this user were signed out.")
	if !u.Active() {
		fmt.Println("Note: this account is deactivated; an admin must reactivate it before it can sign in.")
	}
	return nil
}

// loadConfig parses the only flag a command accepts, --config, and loads that file
// (default: telltale.yml next to the binary).
func loadConfig(cmd string, args []string) (*config.Config, error) {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	path := fs.String("config", "", "path to telltale.yml (default: next to the binary)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected arguments %v: settings go in telltale.yml", fs.Args())
	}
	return readConfig(*path)
}

// readConfig loads path, or telltale.yml next to the binary when path is empty.
func readConfig(path string) (*config.Config, error) {
	if path == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	return config.Load(path)
}
