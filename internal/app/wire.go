// Package app is the composition root: the only place that knows which concrete adapters
// back each port. Modules receive their dependencies through constructors; they never open
// databases, read config or pick adapters themselves.
package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata" // org time zones work on hosts without zoneinfo (static binary)

	"github.com/ketanip/telltale/internal/api"
	"github.com/ketanip/telltale/internal/modules/alerts"
	"github.com/ketanip/telltale/internal/modules/alerts/issuesql"
	"github.com/ketanip/telltale/internal/modules/errortracker"
	"github.com/ketanip/telltale/internal/modules/errortracker/agentwork"
	"github.com/ketanip/telltale/internal/modules/errortracker/retention"
	"github.com/ketanip/telltale/internal/modules/errortracker/search"
	_ "github.com/ketanip/telltale/internal/modules/errortracker/search/sqlitesearch" // Searcher for db.Engine
	_ "github.com/ketanip/telltale/internal/modules/errortracker/sqlitestore"         // Store and IssueReader adapters for db.Engine
	"github.com/ketanip/telltale/internal/modules/errortracker/workflow"
	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/proposals"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/modules/ingest/filters"
	_ "github.com/ketanip/telltale/internal/modules/ingest/memquota" // Quotas adapter "memory"
	"github.com/ketanip/telltale/internal/modules/ingest/scrub"
	"github.com/ketanip/telltale/internal/modules/monitors"
	"github.com/ketanip/telltale/internal/modules/notifications"
	"github.com/ketanip/telltale/internal/modules/notifications/digestsql"
	"github.com/ketanip/telltale/internal/modules/ops"
	"github.com/ketanip/telltale/internal/modules/ops/activityview"
	"github.com/ketanip/telltale/internal/modules/ops/backup"
	"github.com/ketanip/telltale/internal/modules/ops/conformance"
	"github.com/ketanip/telltale/internal/modules/ops/selfmon"
	"github.com/ketanip/telltale/internal/modules/projects"
	"github.com/ketanip/telltale/internal/modules/releases"
	"github.com/ketanip/telltale/internal/modules/sourcemaps"
	_ "github.com/ketanip/telltale/internal/modules/sourcemaps/diskblob" // BlobStore "disk"
	"github.com/ketanip/telltale/internal/platform/activity"
	"github.com/ketanip/telltale/internal/platform/clock"
	"github.com/ketanip/telltale/internal/platform/config"
	"github.com/ketanip/telltale/internal/platform/db"
	"github.com/ketanip/telltale/internal/platform/eventbus"
	"github.com/ketanip/telltale/internal/server"
	"github.com/ketanip/telltale/web"
)

// QuotaDriver is the ingest Quotas adapter in use. Only the in-memory one exists in v1.
const QuotaDriver = "memory"

// App is a fully wired Telltale instance.
type App struct {
	HTTP     *http.Server
	DB       *db.DB
	Projects *projects.Repository
	Keys     *projects.KeyResolver
	Queue    *errortracker.Queue
	Writer   *errortracker.Writer
	Bus      *eventbus.Memory
	Outcomes *ops.OutcomeRecorder

	Identity  *identity.Service
	Tokens    *tokens.Service
	Workflow  *workflow.Service
	Search    search.Searcher
	Retention *retention.Job
	Eraser    *retention.Eraser
	Activity  *activityview.Service

	Notifications *notifications.Service
	Monitors      *monitors.Service
	Proposals     *proposals.Service
	AgentWork     *agentwork.Service
	Sourcemaps    *sourcemaps.Service
	Mon           *selfmon.Monitor
	// Backup is set by `serve` after replication starts (nil = backups off); read by self-monitoring.
	Backup        atomic.Pointer[backup.Service]
	AgentTriggers *agentwork.Triggers
	Releases      *releases.Service
	Alerts        *alerts.Service
	Issues        errortracker.IssueReader
	API           *api.API

	log     *slog.Logger
	running atomic.Bool // batch writer started and not yet closing (/readyz)

	stopWorkers  context.CancelFunc // background jobs (snooze expiry, retention, token flush, session prune)
	workers      sync.WaitGroup
	cancelOwners func()
	cancelAlerts func()
	workCtx      context.Context // cancelled by Shutdown (stopWorkers)
	cancelAgentT func()
}

// OpenDB opens the database named by cfg (data_dir/telltale.db). Used by serve (through New)
// and by the ops commands such as migrate.
func OpenDB(ctx context.Context, cfg *config.Config) (*db.DB, error) {
	return db.Open(ctx, cfg.DataDir, cfg.Database)
}

// OpenMigratedDB opens the database and refuses it while migrations are pending (serve and the ops
// commands that write never migrate; rule 5).
func OpenMigratedDB(ctx context.Context, cfg *config.Config) (*db.DB, error) {
	d, err := OpenDB(ctx, cfg)
	if err != nil {
		return nil, err
	}
	todo, err := d.Pending(ctx)
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	if len(todo) > 0 {
		_ = d.Close()
		ids := make([]string, len(todo))
		for i, m := range todo {
			ids[i] = m.ID()
		}
		cmd := "telltale migrate"
		if p := cfg.Path(); p != "" {
			cmd += " --config " + p
		}
		return nil, fmt.Errorf("database %s has %d pending migration(s) (%s): back it up, then run `%s`",
			d.Path(), len(todo), strings.Join(ids, ", "), cmd)
	}
	return d, nil
}

// New wires every module and adapter and starts the background workers (batch writer, outcome
// recorder, event bus). It opens the database and refuses to start while migrations are pending. The
// HTTP server is returned unstarted: the caller runs ListenAndServe (or uses HTTP.Handler in tests) and
// must call Shutdown. logger nil means slog.Default().
//
// Ingest path: SDK → ingest handler (KeyResolver with compiled inbound filters, filters, scrubber,
// memory quotas, ops outcomes) → errortracker Queue → batch Writer (discard-by-hash, sqlitestore) →
// SQLite; domain events go to the in-memory bus after commit.
func New(ctx context.Context, cfg *config.Config, version string, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = slog.Default()
	}
	logCompliance(logger, cfg)

	trusted, err := trustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		return nil, err
	}
	prefix, err := pathPrefix(cfg.URL)
	if err != nil {
		return nil, err
	}
	scrubber, err := scrub.New(cfg.Privacy, cfg.Compliance.Mode)
	if err != nil {
		return nil, fmt.Errorf("privacy: %w", err)
	}
	quotas, err := ingest.QuotaDrivers.Open(QuotaDriver, ingest.DefaultQuotaConfig())
	if err != nil {
		return nil, err
	}

	d, err := OpenMigratedDB(ctx, cfg)
	if err != nil {
		return nil, err
	}
	clk := clock.System{}
	store, err := errortracker.StoreDrivers.Open(db.Engine, errortracker.StoreConfig{DB: d, Clock: clk, Logger: logger})
	if err != nil {
		_ = d.Close()
		return nil, err
	}

	a := &App{DB: d, log: logger}
	a.Projects = projects.NewRepository(d, clk)
	a.Keys = projects.NewKeyResolver(d, projects.ResolverOptions{Clock: clk})
	a.Projects.OnChange(a.Keys.InvalidateProject)
	a.Outcomes = ops.NewOutcomeRecorder(d, ops.RecorderOptions{Logger: logger})
	a.Bus = eventbus.NewMemory(logger, 0)

	in := cfg.Ingest
	mc := cfg.Monitors
	a.Monitors = monitors.New(monitors.Deps{DB: d, Clock: clk, Publisher: a.Bus, Logger: logger},
		monitors.Options{AllowPrivateTargets: mc.AllowPrivateTargets, MaxUptimeMonitors: mc.MaxUptimeMonitors,
			UptimeConcurrency: mc.UptimeConcurrency, MaxUptimeTimeout: mc.MaxUptimeTimeout,
			CheckInRetention: time.Duration(mc.CheckInRetentionDays) * 24 * time.Hour, HeartbeatPerMinute: mc.HeartbeatPerMinute})
	a.Releases = releases.New(releases.Deps{DB: d, Clock: clk, NextRelease: workflow.AssignNextRelease,
		Projects: releaseProjects{a.Projects}, Logger: logger})

	blobs, err := sourcemaps.BlobStores.Open("disk", sourcemaps.BlobStoreConfig{DataDir: cfg.DataDir})
	if err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("sourcemaps blob store: %w", err)
	}
	a.Sourcemaps = sourcemaps.New(sourcemaps.Deps{DB: d, Blobs: blobs, Projects: sourcemapProjects{a.Projects}, Clock: clk,
		Logger: logger}, sourcemaps.Options{BaseURL: cfg.BaseURL()})

	a.Queue = errortracker.NewQueue(in.QueueSize)
	a.Writer = errortracker.NewWriter(a.Queue, errortracker.WriterDeps{
		Store:      store,
		Publisher:  a.Bus,
		Logger:     logger,
		Duplicates: duplicateOutcomes{a.Outcomes},
		Discards:   hashDiscarder{keys: a.Keys, outcomes: a.Outcomes, log: logger},
		CheckIns:   a.Monitors.CheckIns(),
		Sessions:   a.Releases.Sessions(),
		// JS events are symbolicated before grouping (outside the write transaction).
		Symbolicator: a.Sourcemaps,
	}, errortracker.WriterConfig{BatchSize: in.BatchSize, FlushInterval: in.FlushInterval, Processors: in.Processors})
	a.Writer.Start()
	a.running.Store(true)

	err = a.wireServices(ctx, cfg, clk, store)
	if err == nil {
		err = a.wireAPI(cfg, version, clk, trusted)
	}
	if err != nil {
		_ = a.Writer.Close(ctx)
		_ = a.Bus.Close(ctx)
		_ = a.Outcomes.Close(ctx)
		_ = d.Close()
		return nil, err
	}

	opts := IngestOptions(cfg)
	opts.PathPrefix = prefix
	opts.TrustedProxies = trusted
	deps := ingest.Deps{
		Keys:     a.Keys,
		Queue:    a.Queue,
		Quotas:   quotas,
		Outcomes: a.Outcomes,
		Clock:    clk,
		Filter:   filters.New(),
		Scrubber: scrubber,
		Logger:   logger,
	}
	// Test-only live SDK conformance endpoints (config refuses them unless server.listen is loopback).
	var conf *conformance.Service
	if cfg.Conformance.Enabled {
		if conf, err = a.wireConformance(); err != nil {
			_ = a.Shutdown(ctx)
			return nil, err
		}
		deps.Queue, deps.Outcomes, deps.Scrubber = conf.Queue(deps.Queue), conf.Outcomes(deps.Outcomes), conf.Scrubber()
	}
	var h http.Handler = ingest.NewHandler(deps, opts)
	if conf != nil {
		h = conf.Wrap(h)
	}

	a.HTTP = server.New(server.Config{
		Addr:    cfg.Server.Listen,
		Version: version,
		Health:  []server.HealthCheck{{Name: "db", Check: d.Ping}},
		Ready: []server.HealthCheck{
			{Name: "db", Check: d.Ping},
			{Name: "writer", Check: func(context.Context) error {
				if !a.running.Load() {
					return errors.New("batch writer not running")
				}
				return nil
			}},
		},
		Metrics: a.metrics,
		HSTS:    strings.HasPrefix(cfg.BaseURL(), "https://"),
		Routes: []server.Route{
			func(mux *http.ServeMux) { ingest.Mount(mux, h, prefix) },
			func(mux *http.ServeMux) { a.API.Mount(mux) },
			// Public by unguessable token (heartbeat pings, status badges): no session middleware.
			func(mux *http.ServeMux) { monitors.Mount(mux, a.Monitors, prefix) },
			// The embedded UI: catch-all GET <prefix>/, more specific patterns above win.
			server.SPA(web.FS(), cfg.BaseURL()),
			// sentry-cli source map uploads (chunk upload, artifact bundles, legacy release files).
			func(mux *http.ServeMux) {
				sourcemaps.Mount(mux, sourcemaps.NewHandler(a.Sourcemaps, sourcemapAuth{a.Tokens}, a.Identity), prefix)
			},
			// sentry-cli releases / deploys (Bearer API token).
			func(mux *http.ServeMux) {
				releases.MountCLI(mux, releases.NewCLIHandler(a.Releases, cliAuth{a.Tokens}, a.Identity), prefix)
			},
			func(mux *http.ServeMux) {
				if conf != nil {
					conf.Mount(mux, prefix)
				}
			},
		},
	})
	return a, nil
}

// wireConformance builds the test-only conformance endpoints (package ops/conformance). Scrubbing is the
// fixed conformance setup (EXPECT_FORMAT.md 2.1: default rule sets, compliance mode none) with the ip mode
// each fixture asks for; telltale.yml privacy settings do not apply while it is on.
func (a *App) wireConformance() (*conformance.Service, error) {
	a.log.Warn("CONFORMANCE MODE IS ON: unauthenticated /__conformance endpoints can create and reset projects " +
		"and DSN keys, and ingest scrubbing uses the fixed test setup. This is for the SDK conformance suite only; " +
		"never enable `conformance:` in production.")
	return conformance.New(conformance.Deps{
		Projects: conformanceProjects{repo: a.Projects, keys: a.Keys},
		NewScrubber: func(ip string) (ingest.Scrubber, error) {
			on := true
			return scrub.New(config.Privacy{Scrubbing: config.Scrubbing{Enabled: &on, RuleSets: config.DefaultRuleSets,
				Replacement: config.DefaultReplacement, IP: ip}}, config.ModeNone)
		},
		Processed: func() int64 {
			s := a.Writer.Stats()
			return s.Events + s.Duplicates + s.Failed + s.Discarded + s.OtherUnits
		},
		Logger: a.log,
	})
}

// conformanceProjects adapts the projects repository to conformance.Projects.
type conformanceProjects struct {
	repo *projects.Repository
	keys *projects.KeyResolver
}

func (c conformanceProjects) ResetFixedProject(ctx context.Context, s conformance.ProjectSetup) error {
	fp := projects.FixedProject{ID: s.ID, AllowedOrigins: s.AllowedOrigins}
	switch s.KeyState {
	case conformance.KeyUnknown:
		fp.UnknownKeys = s.PublicKeys
	default:
		for _, k := range s.PublicKeys {
			fp.Keys = append(fp.Keys, projects.FixedKey{PublicKey: k, Enabled: s.KeyState != conformance.KeyDisabled})
		}
	}
	err := c.repo.PutFixedProject(ctx, projects.SystemActor("conformance"), fp)
	c.keys.InvalidateAll() // a key moved from another project or renamed away must not resolve from cache
	return err
}

// wireServices builds the management-side services (identity, tokens, issue workflow, search, retention,
// activity view) and starts their background jobs. The admin user is bootstrapped on every start (a no-op
// once any user exists).
func (a *App) wireServices(ctx context.Context, cfg *config.Config, clk clock.Clock, store errortracker.Store) error {
	key, created, err := identity.LoadOrCreateSecretKey(cfg.AuthSecretKeyPath())
	if err != nil {
		return fmt.Errorf("auth.secret_key_file: %w", err)
	}
	keys, err := identity.NewKeys(key)
	if err != nil {
		return err
	}
	if created {
		var n int
		if err := a.DB.Read().QueryRowContext(ctx, `SELECT count(*) FROM user_totp`).Scan(&n); err == nil && n > 0 {
			a.log.Error("a new secret key was created but 2FA secrets exist: they cannot be decrypted; restore the old key file or reset 2FA",
				"key_file", cfg.AuthSecretKeyPath(), "totp_users", n)
		}
	}
	a.Identity, err = identity.New(identity.Deps{DB: a.DB, Clock: clk, Logger: a.log, Keys: keys,
		Policy: identity.PolicyFromConfig(cfg.Auth), BaseURL: cfg.BaseURL()})
	if err != nil {
		return err
	}
	if _, err := a.Identity.Bootstrap(ctx); err != nil {
		return fmt.Errorf("bootstrap admin user: %w", err)
	}

	day := time.UTC
	if org, err := a.Identity.GetOrg(ctx); err == nil && org.Timezone != "" {
		if loc, err := time.LoadLocation(org.Timezone); err == nil {
			day = loc
		}
	}
	a.Tokens = tokens.New(a.DB, tokens.Options{Clock: clk, Users: a.Identity, Day: day, Logger: a.log})
	a.Identity.OnUserChange(a.Tokens.InvalidateUser)

	cache, _ := store.(workflow.CacheInvalidator)
	a.Workflow = workflow.New(a.DB, clk, workflow.Deps{Cache: cache, Projects: a.Keys, Users: a.Identity,
		Publisher: a.Bus, Logger: a.log})
	a.cancelOwners = workflow.NewOwnershipAssigner(a.DB, clk, a.Identity, a.log).Subscribe(a.Bus)

	a.Search, err = search.Drivers.Open(db.Engine, search.Config{DB: a.DB, Clock: clk})
	if err != nil {
		return err
	}
	a.Retention = retention.New(a.DB, clk, retention.Options{Logger: a.log})
	a.Eraser = retention.NewEraser(a.DB, clk, 0)
	a.Activity = activityview.New(a.DB, clk)

	if err := a.wireAlerts(cfg, clk, key); err != nil {
		return err
	}

	wctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a.stopWorkers = cancel
	a.workCtx = wctx
	a.goWorker(func() { a.Workflow.Run(wctx, time.Minute) })
	a.goWorker(func() { a.Retention.Run(wctx, 6*time.Hour) })
	a.goWorker(func() { a.Tokens.Run(wctx, 0) })
	a.goWorker(func() { a.Notifications.Run(wctx) })
	a.goWorker(func() { a.Alerts.Run(wctx, time.Minute) })
	a.goWorker(func() { a.Monitors.Run(wctx) })
	a.goWorker(func() { a.AgentWork.Run(wctx, time.Minute) })
	a.goWorker(func() { a.AgentTriggers.Run(wctx) })
	a.goWorker(func() { a.Sourcemaps.Run(wctx, 6*time.Hour) })
	a.Mon = selfmon.New(cfg.SelfMonitoring, selfmon.Sources{
		DBPath: a.DB.Path(), DataDir: cfg.DataDir,
		Queue:              func() (int, int) { return a.Queue.Len(), a.Queue.Cap() },
		WriterFailed:       func() int64 { return a.Writer.Stats().Failed },
		OutcomeDropped:     a.Outcomes.Dropped,
		OutcomeFlushErrors: a.Outcomes.FlushErrors,
		Notifications:      a.notifyHealth,
		Backup:             a.backupHealth(),
	}, a.Bus, a.log, nil)
	a.Mon.Tick(ctx) // /metrics has data from the first scrape
	a.goWorker(func() { a.Mon.Run(wctx) })
	if cfg.Notifications.DigestEnabled() {
		a.goWorker(func() {
			a.Notifications.RunDigest(wctx, notifications.DigestOptions{Source: digestsql.New(a.DB.Read(), cfg.BaseURL()),
				Timezone: orgTimezone{a.Identity}, Weekday: cfg.Notifications.DigestWeekday(), Hour: cfg.Notifications.Digest.Hour})
		})
	}
	a.goWorker(func() {
		tk := time.NewTicker(10 * time.Minute)
		defer tk.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-tk.C:
				if _, err := a.Identity.PruneExpired(wctx); err != nil && wctx.Err() == nil {
					a.log.Warn("session prune failed", "err", err)
				}
			}
		}
	})
	return nil
}

// wireAPI builds the management API (task 5.4) on the services; New mounts it next to ingest.
func (a *App) wireAPI(cfg *config.Config, version string, clk clock.Clock, trusted []netip.Prefix) error {
	var err error
	if a.Issues, err = errortracker.ReaderDrivers.Open(db.Engine, errortracker.ReaderConfig{DB: a.DB}); err != nil {
		return err
	}
	defFilters, err := json.Marshal(filters.DefaultConfig())
	if err != nil {
		return err
	}
	a.Proposals = proposals.New(a.DB, proposals.Options{Clock: clk, Budget: a.Tokens, Logger: a.log})
	a.goWorker(func() { a.Proposals.Run(a.workCtx, time.Minute) }) // expiry sweep
	a.API, err = api.New(api.Deps{
		Config: cfg, Version: version,
		Identity: a.Identity, Tokens: a.Tokens, Workflow: a.Workflow, Search: a.Search, Issues: a.Issues,
		Eraser: a.Eraser, Activity: a.Activity, Projects: a.Projects,
		Notifications: a.Notifications, Alerts: a.Alerts, Monitors: a.Monitors, Releases: a.Releases,
		TrustedProxies:        trusted,
		DefaultInboundFilters: defFilters,
		DSN:                   func(publicKey string, projectID int64) (string, error) { return DSN(cfg, publicKey, projectID) },
		// Not atomic with the write: the workflow and projects services take no budget hook yet, so the
		// budget is checked on the read pool just before the call (see docs/guides/api.md).
		Budget: func(ctx context.Context, p tokens.Principal) error {
			_, err := a.Tokens.CheckBudget(ctx, a.DB.Read(), p)
			return err
		},
		Proposals:     a.Proposals,
		AgentWork:     a.AgentWork,
		AgentTriggers: a.AgentTriggers,
		BudgetUsed: func(ctx context.Context, p tokens.Principal) (int, error) {
			return a.Tokens.BudgetUsed(ctx, a.DB.Read(), p.TokenID, p.DailyActionBudget)
		},
		Clock:  clk,
		Logger: a.log,
	})
	return err
}

// wireAlerts builds notifications (channels, deliveries, digest) and the alert engine. Channel secrets are
// sealed with a key derived from the same master secret as identity (a separate HMAC-derived key).
func (a *App) wireAlerts(cfg *config.Config, clk clock.Clock, key []byte) error {
	pw, err := cfg.SMTPPassword()
	if err != nil {
		return fmt.Errorf("notifications.smtp: %w", err)
	}
	sealer, err := notifications.NewAESSealer(key)
	if err != nil {
		return err
	}
	ads, err := notifications.OpenAll(notifications.Env{Config: cfg.Notifications, SMTPPassword: pw, Clock: clk, Log: a.log})
	if err != nil {
		return err
	}
	a.Notifications, err = notifications.New(notifications.Deps{DB: a.DB, Clock: clk, Logger: a.log, Sealer: sealer,
		Adapters: ads, Users: userDirectory{a.Identity}, Branding: brandSource{id: a.Identity, baseURL: cfg.BaseURL()},
		BaseURL: cfg.BaseURL(), MaxAttempts: cfg.Notifications.MaxAttempts,
		Retention: cfg.Notifications.DeliveryLogRetention, SendTimeout: cfg.Notifications.SendTimeout})
	if err != nil {
		return err
	}
	a.Alerts, err = alerts.New(alerts.Deps{DB: a.DB, Clock: clk, Logger: a.log, Facts: issuesql.New(a.DB.Read()),
		Notifier: a.Notifications, BaseURL: cfg.BaseURL(),
		Org: alerts.ThrottleFunc(func(ctx context.Context) (time.Duration, error) {
			o, err := a.Identity.GetOrg(ctx)
			return time.Duration(o.AlertThrottleSeconds) * time.Second, err
		})})
	if err != nil {
		return err
	}
	a.AgentWork = agentwork.New(agentwork.Deps{DB: a.DB, Clock: clk, Resolver: a.Workflow, Logger: a.log})
	a.AgentTriggers, err = agentwork.NewTriggers(agentwork.TriggerDeps{DB: a.DB, Clock: clk, Sealer: sealer,
		Matcher: agentwork.SearchMatcher{Search: a.Search},
		HTTP:    notifications.NewHTTPClient(cfg.Notifications.AllowPrivateTargets, cfg.Notifications.SendTimeout),
		BaseURL: cfg.BaseURL(), Logger: a.log})
	if err != nil {
		return err
	}
	a.cancelAgentT = a.AgentTriggers.Subscribe(a.Bus)

	registerMonitorAlerts(a.Alerts, cfg.BaseURL())
	a.cancelAlerts = a.Alerts.Subscribe(a.Bus)
	return nil
}

// notifyHealth is the notification backlog for self-monitoring (pending deliveries; partial index _due).
func (a *App) notifyHealth() selfmon.NotifyHealth {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var h selfmon.NotifyHealth
	_ = a.DB.Read().QueryRowContext(ctx, `SELECT count(*) FROM notification_deliveries WHERE status = 'pending'`).Scan(&h.Backlog)
	return h
}

// backupHealth reads the backup service set by serve; Status reads the replica, so it is cached for 30 s.
func (a *App) backupHealth() func() selfmon.BackupHealth {
	var (
		mu     sync.Mutex
		synced time.Time
		at     time.Time
	)
	return func() selfmon.BackupHealth {
		bk := a.Backup.Load()
		if bk == nil {
			return selfmon.BackupHealth{}
		}
		h := selfmon.BackupHealth{Enabled: true}
		mu.Lock()
		if time.Since(at) > 30*time.Second {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if st, err := bk.Status(ctx); err == nil {
				synced = st.LastSyncedAt
			}
			cancel()
			at = time.Now()
		}
		h.LastSyncedAt = synced
		mu.Unlock()
		if res, ok := bk.LastVerify(); ok {
			h.VerifyAt, h.VerifyOK = res.At, res.OK
			if len(res.Problems) > 0 {
				h.VerifyNote = res.Problems[0]
			}
		}
		return h
	}
}

// registerMonitorAlerts turns monitor events into alert signals (alerts never imports monitors). A timeout
// fires monitor_failed rules.
func registerMonitorAlerts(svc *alerts.Service, baseURL string) {
	src := func(trigger, title string, resolves bool, get func(eventbus.Event) (monitors.MonitorEvent, bool)) alerts.SourceFunc {
		return func(e eventbus.Event) (alerts.Signal, bool) {
			m, ok := get(e)
			if !ok {
				return alerts.Signal{}, false
			}
			level := "error"
			if resolves {
				level = "info"
			}
			var fields []notifications.Field
			if m.Reason != "" {
				fields = append(fields, notifications.Field{Name: "Reason", Value: m.Reason})
			}
			return alerts.Signal{Trigger: trigger, ProjectID: m.ProjectID, SubjectType: alerts.SubjectMonitor,
				SubjectID: m.MonitorID, Title: fmt.Sprintf("Monitor %s %s", m.Name, title), Headline: m.Name,
				URL: fmt.Sprintf("%s/monitors/%d", strings.TrimRight(baseURL, "/"), m.MonitorID), Level: level,
				Tags: map[string]string{"monitor.slug": m.Slug, "monitor.kind": m.Kind}, Fields: fields,
				At: m.At, Resolves: resolves}, true
		}
	}
	svc.RegisterSource(monitors.TopicMonitorMissed, src(alerts.TriggerMonitorMissed, "missed a check-in", false,
		func(e eventbus.Event) (monitors.MonitorEvent, bool) {
			m, ok := e.(monitors.MonitorMissed)
			return m.MonitorEvent, ok
		}))
	svc.RegisterSource(monitors.TopicMonitorFailed, src(alerts.TriggerMonitorFailed, "failed", false,
		func(e eventbus.Event) (monitors.MonitorEvent, bool) {
			m, ok := e.(monitors.MonitorFailed)
			return m.MonitorEvent, ok
		}))
	svc.RegisterSource(monitors.TopicMonitorTimeout, src(alerts.TriggerMonitorFailed, "timed out", false,
		func(e eventbus.Event) (monitors.MonitorEvent, bool) {
			m, ok := e.(monitors.MonitorTimeout)
			return m.MonitorEvent, ok
		}))
	svc.RegisterSource(monitors.TopicMonitorRecovered, src(alerts.TriggerMonitorRecovered, "recovered", true,
		func(e eventbus.Event) (monitors.MonitorEvent, bool) {
			m, ok := e.(monitors.MonitorRecovered)
			return m.MonitorEvent, ok
		}))
}

// releaseProjects adapts the projects repository to the releases port.
type releaseProjects struct{ r *projects.Repository }

func (a releaseProjects) ProjectBySlug(ctx context.Context, slug string) (releases.Project, error) {
	p, err := a.r.GetProjectBySlug(ctx, slug)
	if err != nil {
		return releases.Project{}, releases.ErrNotFound
	}
	return releases.Project{ID: p.ID, Slug: p.Slug, Name: p.Name}, nil
}

func (a releaseProjects) ProjectByID(ctx context.Context, id int64) (releases.Project, error) {
	p, err := a.r.GetProject(ctx, id)
	if err != nil {
		return releases.Project{}, releases.ErrNotFound
	}
	return releases.Project{ID: p.ID, Slug: p.Slug, Name: p.Name}, nil
}

// sourcemapProjects resolves the project slugs sentry-cli sends.
type sourcemapProjects struct{ r *projects.Repository }

func (a sourcemapProjects) ProjectIDBySlug(ctx context.Context, slug string) (int64, error) {
	p, err := a.r.GetProjectBySlug(ctx, slug)
	if err != nil {
		return 0, sourcemaps.ErrNotFound
	}
	return p.ID, nil
}

// sourcemapAuth authenticates sentry-cli uploads with API/agent tokens.
type sourcemapAuth struct{ t *tokens.Service }

func (a sourcemapAuth) AuthenticateUpload(ctx context.Context, bearer, action string) (sourcemaps.Caller, error) {
	p, err := a.t.Authenticate(ctx, bearer)
	if err != nil {
		return sourcemaps.Caller{}, sourcemaps.ErrUnauthorized
	}
	if ok, _ := a.t.Allow(p); !ok {
		return sourcemaps.Caller{}, sourcemaps.ErrRateLimited
	}
	if action == sourcemaps.ActionRead {
		if !p.Has(tokens.ScopeProjectsRead) && !p.Has(tokens.ScopeSourcemapsWrite) {
			return sourcemaps.Caller{}, sourcemaps.ErrForbidden
		}
	} else if !p.Has(tokens.ScopeSourcemapsWrite) || p.Decide(action) != tokens.Allow {
		return sourcemaps.Caller{}, sourcemaps.ErrForbidden
	}
	return sourcemaps.Caller{Actor: p.Actor(activity.ViaCLI), Details: p.TokenDetails(nil)}, nil
}

// cliAuth authenticates sentry-cli requests with API/agent tokens (same rules as the management API).
type cliAuth struct{ t *tokens.Service }

func (a cliAuth) AuthenticateCLI(ctx context.Context, bearer string, write bool) (releases.Caller, error) {
	p, err := a.t.Authenticate(ctx, bearer)
	if err != nil {
		return releases.Caller{}, releases.ErrUnauthorized
	}
	if ok, _ := a.t.Allow(p); !ok {
		return releases.Caller{}, releases.ErrRateLimited
	}
	need := tokens.ScopeProjectsRead
	if write {
		need = tokens.ScopeReleasesWrite
	}
	if !p.Has(need) || (write && p.Decide("release.create") != tokens.Allow) {
		return releases.Caller{}, releases.ErrForbidden
	}
	return releases.Caller{Actor: p.Actor(activity.ViaCLI), Details: p.TokenDetails(nil)}, nil
}

// userDirectory adapts identity users to the notifications port.
type userDirectory struct{ id *identity.Service }

func toRecipient(u identity.User) notifications.Recipient {
	name := u.DisplayName
	if name == "" {
		name = u.Username
	}
	return notifications.Recipient{ID: u.ID, Name: name, Email: u.Email, Active: u.Active()}
}

func (d userDirectory) Recipient(ctx context.Context, id int64) (notifications.Recipient, error) {
	u, err := d.id.GetUser(ctx, id)
	if err != nil {
		return notifications.Recipient{}, err
	}
	return toRecipient(u), nil
}

func (d userDirectory) Recipients(ctx context.Context) ([]notifications.Recipient, error) {
	us, err := d.id.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]notifications.Recipient, 0, len(us))
	for _, u := range us {
		out = append(out, toRecipient(u))
	}
	return out, nil
}

// brandSource builds notification branding from the org's branding (D25).
type brandSource struct {
	id      *identity.Service
	baseURL string
}

func (b brandSource) NotificationBrand(ctx context.Context) (notifications.Brand, error) {
	br, err := b.id.GetBranding(ctx)
	if err != nil {
		return notifications.Brand{}, err
	}
	kinds := make([]string, 0, len(br.Assets))
	for _, x := range br.Assets {
		kinds = append(kinds, x.Kind)
	}
	return notifications.BuildBrand(br.AppName, kinds, b.baseURL, api.BasePath+"/public/branding/{kind}"), nil
}

// orgTimezone is the digest's time zone: the organisation's.
type orgTimezone struct{ id *identity.Service }

func (o orgTimezone) Timezone(ctx context.Context) (*time.Location, error) {
	org, err := o.id.GetOrg(ctx)
	if err != nil || org.Timezone == "" {
		return time.UTC, err
	}
	return time.LoadLocation(org.Timezone)
}

func (a *App) goWorker(fn func()) {
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		fn()
	}()
}

// IngestOptions maps the `ingest:` section of telltale.yml onto the ingest handler options. PathPrefix and
// TrustedProxies are filled by New.
func IngestOptions(cfg *config.Config) ingest.Options {
	in := cfg.Ingest
	o := ingest.DefaultOptions()
	o.MaxBodySize = int64(in.MaxBodySize)
	o.MaxEnvelopeSize = int64(in.MaxEnvelopeSize)
	o.MaxItems = in.MaxItems
	o.MaxEventSize = int64(in.MaxEventSize)
	o.MaxCheckInSize = int64(in.MaxCheckInSize)
	o.MaxSessionSize = int64(in.MaxSessionSize)
	o.MaxInFlight = in.MaxInFlight
	o.BackpressureRetryAfter = in.BackpressureRetryAfter
	o.DefaultDailyCap = in.DefaultDailyCap
	return o
}

// Shutdown stops in dependency order: the HTTP server (no new envelopes; waits for requests in flight),
// the batch writer (drains the queue, D28), the event bus (delivers what the writer published), the
// outcome recorder (final flush) and the database. Everything is bounded by ctx; errors are joined.
func (a *App) Shutdown(ctx context.Context) error {
	var errs []error
	if a.HTTP != nil {
		errs = append(errs, a.HTTP.Shutdown(ctx))
	}
	a.running.Store(false)
	if a.cancelOwners != nil {
		a.cancelOwners()
	}
	if a.cancelAlerts != nil {
		a.cancelAlerts()
	}
	if a.cancelAgentT != nil {
		a.cancelAgentT()
	}
	if a.stopWorkers != nil {
		a.stopWorkers()
		a.workers.Wait() // token last_used flush etc. finish before the database closes
	}
	start := time.Now()
	if err := a.Writer.Close(ctx); err != nil {
		errs = append(errs, err)
	} else {
		st := a.Writer.Stats()
		a.log.Info("batch writer drained", "events_stored", st.Events, "batches", st.Batches, "took", time.Since(start).Round(time.Millisecond))
	}
	if a.Sourcemaps != nil {
		a.Sourcemaps.Close() // background bundle assembly
	}
	errs = append(errs, a.Bus.Close(ctx), a.Outcomes.Close(ctx), a.DB.Close())
	return errors.Join(errs...)
}

// logCompliance prints the compliance mode and every setting that differs from the mode's defaults (D29:
// overrides are never silent).
func logCompliance(log *slog.Logger, cfg *config.Config) {
	log.Info("compliance mode", "mode", cfg.Compliance.Mode, "customised", len(cfg.Compliance.Customised))
	for _, c := range cfg.Compliance.Customised {
		log.Warn("compliance setting customised", "mode", cfg.Compliance.Mode, "setting", c)
	}
}

// trustedProxies parses server.trusted_proxies: CIDRs or single addresses.
func trustedProxies(list []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	var errs []error
	for _, s := range list {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		if ip, err := netip.ParseAddr(s); err == nil {
			out = append(out, netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()))
			continue
		}
		errs = append(errs, fmt.Errorf("server.trusted_proxies: %q is not a CIDR or IP address", s))
	}
	return out, errors.Join(errs...)
}

// pathPrefix is the path of telltale.yml `url` without the trailing slash ("" at the root).
func pathPrefix(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	return strings.TrimRight(u.Path, "/"), nil
}

// DSN builds the Sentry DSN of a key from the public base URL (D19: never a hardcoded host):
// scheme://<public key>@host[:port]/<project id>.
func DSN(cfg *config.Config, publicKey string, projectID int64) (string, error) {
	u, err := url.Parse(cfg.BaseURL())
	if err != nil {
		return "", err
	}
	u.User = url.User(publicKey)
	u.Path = strings.TrimRight(u.Path, "/") + fmt.Sprintf("/%d", projectID)
	return u.String(), nil
}

func (a *App) metrics() []server.Metric {
	st := a.Writer.Stats()
	c := func(name, help string, v int64) server.Metric {
		return server.Metric{Name: name, Help: help, Type: "counter", Value: float64(v)}
	}
	g := func(name, help string, v int) server.Metric {
		return server.Metric{Name: name, Help: help, Type: "gauge", Value: float64(v)}
	}
	out := []server.Metric{
		g("telltale_ingest_queue_units", "Work units waiting in the ingest queue.", a.Queue.Len()),
		g("telltale_ingest_queue_capacity_units", "Capacity of the ingest queue (ingest.queue_size).", a.Queue.Cap()),
		c("telltale_writer_batches_total", "Batches flushed by the batch writer.", st.Batches),
		c("telltale_writer_events_stored_total", "Events stored.", st.Events),
		c("telltale_writer_events_duplicate_total", "Events not stored because their event_id already existed.", st.Duplicates),
		c("telltale_writer_events_discarded_total", "Events dropped because their grouping hash is discarded.", st.Discarded),
		c("telltale_writer_events_failed_total", "Events dropped after failed writes or preparation.", st.Failed),
		c("telltale_writer_other_units_total", "Non-event work units (check-ins, sessions, client reports) handled.", st.OtherUnits),
		c("telltale_writer_other_units_unpersisted_total", "Non-event work units with no handler yet.", st.DroppedOther),
		c("telltale_outcomes_dropped_batches_total", "Outcome batches dropped because the recorder queue was full.", a.Outcomes.Dropped()),
		c("telltale_outcomes_flush_errors_total", "Failed outcome flush transactions.", a.Outcomes.FlushErrors()),
	}
	if a.Mon != nil {
		out = append(out, a.Mon.Metrics()...)
	}
	return out
}

// duplicateOutcomes records events the store skipped as duplicates as outcome invalid / duplicate_event
// (schema spec section 6, step 3). Ingest already counted them as kept; this adds the downstream verdict.
type duplicateOutcomes struct{ rec ingest.OutcomeRecorder }

func (d duplicateOutcomes) HandleDuplicates(ctx context.Context, dups []errortracker.Duplicate) {
	for _, x := range dups {
		d.rec.RecordOutcomes(ctx, ingest.OutcomeBatch{
			ProjectID: x.ProjectID, KeyID: x.KeyID, Received: time.UnixMilli(x.Received).UTC(), Status: http.StatusOK,
			Outcomes: []ingest.Outcome{{ItemType: string(ingest.ItemEvent), Category: ingest.CategoryError,
				Kind: ingest.OutcomeInvalid, Reason: ingest.InvalidDuplicateEvent}},
		})
	}
}

// hashDiscarder drops events whose grouping hash is on the project's discard list (D15, spec 9.1) and
// records outcome filtered / discarded_hash. The project's compiled filters come from the KeyResolver
// cache; a lookup error fails open (the event is stored).
type hashDiscarder struct {
	keys     *projects.KeyResolver
	outcomes ingest.OutcomeRecorder
	log      *slog.Logger
}

func (h hashDiscarder) DiscardEvent(ctx context.Context, e *errortracker.PreparedEvent) bool {
	c, err := h.keys.ProjectFilters(ctx, e.ProjectID)
	if err != nil {
		h.log.Warn("discard check skipped: cannot load project filters", "project_id", e.ProjectID, "err", err)
		return false
	}
	if c == nil || !filters.DiscardsHash(c, hex.EncodeToString(e.Group.Hash[:])) {
		return false
	}
	h.outcomes.RecordOutcomes(ctx, ingest.OutcomeBatch{
		ProjectID: e.ProjectID, KeyID: e.KeyID, Received: time.UnixMilli(e.ReceivedAt).UTC(), Status: http.StatusOK,
		Outcomes: []ingest.Outcome{{ItemType: string(ingest.ItemEvent), Category: ingest.CategoryError,
			Kind: ingest.OutcomeFiltered, Reason: filters.NameDiscardedHash}},
	})
	return true
}
