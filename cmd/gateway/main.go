// Command gateway is the zapway AI gateway: a data-plane listener and an
// admin-plane listener in one binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/dataplane"
	_ "github.com/zapway/zapway/internal/guardcheck/services/all" // registers the outside guardrail services
	"github.com/zapway/zapway/internal/headroom"
	"github.com/zapway/zapway/internal/jobs"
	"github.com/zapway/zapway/internal/modelwatch"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/security"
	"github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
	_ "github.com/zapway/zapway/providers/all" // registers every built-in provider
)

// storeOpenTimeout bounds opening and migrating the database at startup.
const storeOpenTimeout = time.Minute

// traceFlushTimeout bounds the last span export, so a collector that is down
// cannot hold up shutdown.
const traceFlushTimeout = 5 * time.Second

var (
	version = "dev" // set with -ldflags "-X main.version=..."
	commit  = "none"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is main without os.Exit so tests can drive it. Exit codes: 0 ok or
// --help or --version, 2 usage/config error, 1 runtime failure. Logs go to
// stderr.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, showVersion, err := parseConfig(args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		var ue usageError
		if !errors.As(err, &ue) {
			_, _ = fmt.Fprintf(stderr, "gateway: %v\n", err)
		}
		return 2
	}
	if showVersion {
		_, _ = fmt.Fprintf(stdout, "gateway %s (commit %s)\n", version, commit)
		return 0
	}
	// The probe runs before the logger, cipher or store exist: it must not open
	// the database or read any secret.
	if cfg.Healthcheck {
		return runHealthcheck(ctx, cfg, http.DefaultClient, stderr)
	}

	log, err := newLogger(stderr, cfg.LogLevel, cfg.LogFormat)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 2
	}

	// The cipher is built once, here. The snapshot builder uses it now and the
	// admin API (WI-10) reuses the same value. dec stays an untyped nil
	// interface when the key is unset: a nil *secrets.Cipher stored in it would
	// be non-nil and Build would call a method on nil.
	var (
		dec    snapshot.Decrypter
		cipher *secrets.Cipher // nil when the key is unset: the admin API refuses credential writes
	)
	if cfg.MasterKey.IsSet() {
		c, err := secrets.NewCipher(cfg.MasterKey, cfg.PreviousMasterKey)
		if err != nil {
			log.Error("cipher failed", "error", err)
			return 1
		}
		dec, cipher = c, c
		log.Info("master key loaded", "key_version", c.KeyVersion(), "previous_key", cfg.PreviousMasterKey.IsSet())
	} else {
		log.Warn("GW_MASTER_KEY is not set; provider credentials cannot be stored or decrypted")
	}

	if cfg.RecoverAdmin != "" {
		return runRecoverAdmin(ctx, cfg, log, stdout)
	}

	if cfg.Reencrypt {
		return runReencrypt(ctx, cfg, cipher, log)
	}

	// The price catalogue is loaded before the store opens: a bad override file
	// then fails fast with nothing to clean up, and it needs no database.
	catalogue, err := loadPricing(cfg, log)
	if err != nil {
		log.Error("pricing failed to load", "error", err)
		return 1
	}

	// The store is opened and migrated before any listener binds, so readiness
	// implies a usable store without a database call at probe time. Nothing
	// consumes it directly yet: the snapshot manager reads it below, and the
	// admin API and usage writer take it from here in later work items. The
	// deferred Close runs after shutdown, once the snapshot manager has stopped.
	//
	// Opening has its own bounded context rather than ctx: a signal that
	// arrives mid-migration should not abandon it halfway, and startup must
	// still be able to finish and then shut down cleanly.
	octx, ocancel := context.WithTimeout(context.WithoutCancel(ctx), storeOpenTimeout)
	defer ocancel()
	st, backend, err := openStore(octx, cfg, log)
	if err != nil {
		log.Error("store failed to open", "backend", backend, "error", err)
		return 1
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Error("store failed to close", "error", err)
		}
	}()
	schemaVersion, err := st.SchemaVersion(octx)
	if err != nil {
		log.Error("store schema version unavailable", "backend", backend, "error", err)
		return 1
	}
	if backend == backendSQLite {
		log.Info("store opened", "backend", backend, "db_path", cfg.DBPath, "schema_version", schemaVersion)
	} else {
		// The URL is never logged: it carries a password.
		log.Info("store opened", "backend", backend, "schema_version", schemaVersion)
		log.Info("postgres shares config and usage between replicas; sessions, login throttling, rate limits and budget spend stay per process")
	}

	// The first admin is created before the snapshot manager starts, so the
	// first snapshot already contains the org. Only ids are logged: never the
	// email or the password.
	hasher := auth.NewHasher(auth.HasherOptions{})
	boot, err := admin.Bootstrap(octx, st, hasher, admin.BootstrapOptions{Email: cfg.AdminEmail, Password: cfg.AdminPassword})
	switch {
	case err == nil:
		if boot.Created {
			log.Info("admin bootstrap", "org_id", boot.OrgID, "user_id", boot.UserID, "admin_created", true)
		}
	case errors.Is(err, admin.ErrNoAdmin):
		log.Warn("no admin user exists; set GW_ADMIN_EMAIL and GW_ADMIN_PASSWORD to create one; the admin API cannot be used until then")
	default:
		log.Error("admin bootstrap failed", "error", err)
		return 1
	}

	// The first snapshot is built before any listener binds, so "ready" implies
	// "snapshot loaded" and the request path never reads the database. The
	// manager gets a context that outlives a signal, like the store open above:
	// an interrupt during startup must not abort the first build, and the
	// manager's lifetime is owned by the deferred Stop. Registered after the
	// store's deferred Close, so it runs first.
	mgr := snapshot.NewManager(st, dec, snapshot.Options{Logger: log})
	if err := mgr.Start(context.WithoutCancel(ctx)); err != nil {
		if errors.Is(err, secrets.ErrMasterKeyMissing) {
			log.Error("snapshot failed to build", "error", err,
				"hint", "provider credentials are stored encrypted with GW_MASTER_KEY; set the same key and restart")
		} else {
			log.Error("snapshot failed to build", "error", err)
		}
		return 1
	}
	defer mgr.Stop()
	snap := mgr.Holder().Current()
	stats := snap.Stats()
	log.Info("snapshot loaded",
		"snapshot_version", snap.Version(),
		"keys", stats.Keys,
		"providers", stats.Providers,
		"models", stats.Models,
		"issues", len(snap.Issues()),
	)

	// The usage pipeline is the data plane's only way to persist anything: the
	// request path enqueues, one writer goroutine folds events into per-minute
	// rollups. Its context outlives a signal, and the deferred drain below is
	// its owner. Registered after the store's Close and the manager's Stop, so
	// it runs before both. By then g.shutdown has drained the listeners, so
	// every in-flight handler has emitted.
	// The request log is the pipeline's only destination for bodies. Without
	// one they are stripped on arrival and never held. Its Close is registered
	// before the pipeline's drain, so it runs after it.
	// Settings an admin may change while the gateway runs. A value given on the
	// server wins.
	conf := settings.New(st, serverSettings(cfg), log)

	pipeOpts := telemetry.Options{QueueSize: cfg.UsageQueueSize, Logger: log}
	var logs admin.LogReader
	var retention admin.LogRetention // stays untyped nil without a request log
	if !cfg.LogDatabaseURL.IsZero() {
		// The saved retention is read first: opening drops what is expired.
		keep, err := conf.Retention(octx)
		if err != nil {
			log.Error("request log retention could not be read", "error", err)
			return 1
		}
		sink, err := requestlog.Open(octx, requestlog.Options{DSN: cfg.LogDatabaseURL.Reveal(), Retention: keep, Logger: log})
		if err != nil {
			log.Error("request log failed to open", "error", err)
			return 1
		}
		defer func() {
			if err := sink.Close(); err != nil {
				log.Error("request log failed to close", "error", err)
			}
		}()
		pipeOpts.Traces, logs, retention = sink, sink, sink
		log.Info("request log opened", "retention_days", int(keep/(24*time.Hour)))
		// Every replica follows a changed retention.
		rctx, stop := context.WithCancel(context.WithoutCancel(ctx))
		done := make(chan struct{})
		go func() {
			defer close(done)
			settings.Every(rctx, settings.Poll, settings.Poll, nil, func() {
				keep, err := conf.Retention(rctx)
				if err == nil {
					err = sink.SetRetention(rctx, keep)
				}
				if err != nil && rctx.Err() == nil {
					log.Warn("request log retention not applied", "error", err)
				}
			})
		}()
		defer func() {
			stop()
			<-done
		}()
	}
	pipe := telemetry.New(st, pipeOpts)
	pipe.Start(context.WithoutCancel(ctx))
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := pipe.Shutdown(dctx); err != nil {
			log.Error("usage pipeline shutdown failed", "error", err)
		}
	}()

	// Admission keeps live budget spend in memory; one background flusher owned
	// here is its only writer to the store, so the request path never touches
	// the database. Registered after the store's Close, so the final flush runs
	// before it, and after g.shutdown has drained in-flight requests, so that
	// flush sees every settle. A crash loses at most one flush interval of spend.
	adm := policy.NewAdmitter(policy.AdmitterOptions{Writer: st, Logger: log})
	adm.Start(context.WithoutCancel(ctx))
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := adm.Shutdown(dctx); err != nil {
			log.Error("admission shutdown failed", "error", err)
		}
	}()

	// What headroom configs pick by: the commitments are read on their own
	// goroutine, so a pick reads memory only. Deferred after the store.
	head := headroom.New(headroom.Options{Limits: adm, Store: st, Logger: log})
	head.Start(context.WithoutCancel(ctx))
	defer head.Stop()

	// Which target holds each stored response (D2): read from memory on the
	// request path, written by its own goroutine. Deferred like the admitter.
	responses := affinity.New(affinity.Options{Store: st, Logger: log})
	if err := responses.Start(context.WithoutCancel(ctx)); err != nil {
		log.Error("response affinity failed to load", "error", err)
		return 1
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := responses.Shutdown(dctx); err != nil {
			log.Error("response affinity shutdown failed", "error", err)
		}
	}()

	// Alerts are events in an outbox that every replica sends from, to the
	// channels saved in the database and those set on the server. Deferred before
	// the producers, so it stops after them.
	hub := alerts.NewHub(alerts.HubOptions{Store: st, Cipher: cipher, Guard: cfg.Guard, Server: alertSenders(cfg), Logger: log,
		// The problems of a stopped model watch stay open.
		Active: func(ctx context.Context, kind string) bool {
			return kind != alerts.KindModelWatch || conf.On(ctx, settings.ModelWatch)
		}})
	hub.Start(context.WithoutCancel(ctx))
	defer hub.Stop()

	// Budget alerts read the spend the flusher writes, on their own goroutine.
	// Deferred after the admitter and the store, so it stops before both.
	al := alerts.New(alerts.Options{Store: st, Hub: hub, Refusals: adm, Logger: log})
	al.Start(context.WithoutCancel(ctx))
	defer al.Stop()

	// The watch raises the other alerts from what is stored and from the circuit
	// breaker, which the request path keeps in memory.
	breaker := router.NewBreaker(router.BreakerOptions{Logger: log})
	watcher := alerts.NewWatcher(alerts.WatcherOptions{Store: st, Hub: hub, Circuits: breaker, Logger: log})
	watcher.Start(context.WithoutCancel(ctx))
	defer watcher.Stop()

	// Security checks read stored usage and settings on their own goroutine,
	// beside the request path. Deferred after the store and the snapshot
	// manager, so they stop before both. An admin may turn them on and off.
	var wrongKeys wrongKeySources // set once the data plane exists
	var addresses addressSource
	// An advisory archive is larger than a small /tmp, so it is read beside the
	// database.
	checks := security.New(security.Options{Store: st, Snapshots: mgr.Holder(), Logger: log,
		Version: version, TempDir: filepath.Dir(cfg.DBPath), Alerts: hub, WrongKeys: wrongKeys.list,
		Addresses: addresses.drain, Mailer: alerts.MailerOf(alertSenders(cfg)),
		Enabled: func(ctx context.Context) bool { return conf.On(ctx, settings.SecurityChecks) }})
	checks.Start(context.WithoutCancel(ctx))
	defer checks.Stop()

	// The model watch lists each provider's models on its own goroutine, beside
	// the request path, and changes no model.
	watch := modelwatch.New(modelwatch.Options{
		Deps: modelwatch.Deps{Store: st, Pricing: catalogue},
		List: admin.NewModelLister(admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(),
			Guard: cfg.Guard, Logger: log}),
		Logger: log, Alerts: hub,
		Enabled: func(ctx context.Context) bool { return conf.On(ctx, settings.ModelWatch) },
	})
	watch.Start(context.WithoutCancel(ctx))
	defer watch.Stop()

	// Metrics and traces are read off the same events as usage, in front of the
	// pipeline. Spans are flushed after g.shutdown has drained the listeners.
	metrics := telemetry.NewMetrics()
	metrics.WatchPipeline(pipe.Stats)
	usage := telemetry.Observer{Next: pipe, Metrics: metrics, ProviderType: func(orgID, slug string) (string, bool) {
		p, ok := mgr.Holder().Current().Provider(orgID, slug)
		if !ok {
			return "", false
		}
		return p.Type, true
	}}
	if cfg.Tracing {
		tracing, err := telemetry.NewTracing(context.WithoutCancel(ctx), telemetry.TracingOptions{
			ServiceVersion: version, Logger: log, Metrics: metrics,
		})
		if err != nil {
			log.Error("trace export failed to start", "error", err)
			return 1
		}
		usage.Tracing = tracing
		defer func() {
			dctx, cancel := context.WithTimeout(context.Background(), min(cfg.ShutdownTimeout, traceFlushTimeout))
			defer cancel()
			if err := tracing.Shutdown(dctx); err != nil {
				log.Warn("trace export shutdown failed", "error", err)
			}
		}()
		log.Info("otlp trace export enabled")
	}

	var mailer admin.Mailer // stays untyped nil without SMTP
	if m := alerts.MailerOf(alertSenders(cfg)); m != nil {
		mailer = m
	}
	g := newGateway(cfg, log, dataplane.Deps{
		Snapshots: mgr.Holder(),
		Providers: provider.Default(),
		Usage:     usage,
		Pricing:   catalogue,
		Admitter:  adm,
		Affinity:  responses,
		Health:    breaker,
		Headroom:  head,
		// The pipeline writes the counts with the usage rollups.
		GuardrailHits: pipe,
		Logger:        log,
		Options: dataplane.Options{
			Proxies:         cfg.TrustedProxies,
			RequestTimeout:  cfg.RequestTimeout,
			MaxBodyBytes:    cfg.MaxBodyBytes,
			BodyReadTimeout: cfg.BodyReadTimeout,
		},
	}, admin.Deps{
		Store:     st,
		Cipher:    cipher,
		Providers: provider.Default(),
		Sessions:  auth.NewSessions(auth.SessionOptions{TTL: cfg.SessionTTL}),
		Hasher:    hasher,
		Throttle:  auth.NewThrottle(auth.ThrottleOptions{}),
		Logger:    log,
		Metrics:   metrics.Handler(cfg.MetricsToken),
		Logs:      logs,
		Pricing:   catalogue,
		Security:  checks,
		Proxies:   cfg.TrustedProxies,
		AdminURL:  cfg.AdminURL,
		Mailer:    mailer,

		ModelWatch:     true,
		Settings:       conf,
		Retention:      retention,
		Alerts:         hub,
		ServerSettings: serverOnly(cfg),
	})
	wrongKeys.set(g.dp.WrongKeys())
	addresses.p.Store(g.dp.Addresses())
	metrics.WatchWrongKeys(g.dp.WrongKeys().Total)
	// Async jobs keep what they hold encrypted: without the master key their
	// routes answer 503.
	queue := jobs.New(g.dp, jobs.Config{Store: st, Cipher: cipher, Retention: cfg.JobRetention, Logger: log})
	// Benchmarks need the master key too: rows and answers are kept encrypted.
	bench := benchmark.New(benchmark.Config{Store: st, Cipher: cipher, Gateway: g.dp, Logger: log})
	if err := g.start(); err != nil {
		log.Error("gateway failed to start", "error", err)
		return 1
	}
	queue.Start(context.WithoutCancel(ctx))
	bench.Start(context.WithoutCancel(ctx))
	g.triggers.SetAlerts(hub)
	g.skills.Start(context.WithoutCancel(ctx))
	g.triggers.Start(context.WithoutCancel(ctx))
	g.labels.Start(context.WithoutCancel(ctx))
	log.Info("gateway started",
		"data_addr", g.dataAddr(),
		"admin_addr", g.adminAddr(),
		"version", version,
		"commit", commit,
	)

	code := 0
	select {
	case <-ctx.Done():
	case err := <-g.failed:
		log.Error("listener failed", "error", err)
		code = 1
	}

	// The parent ctx is already cancelled, so shutdown gets a fresh deadline.
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := g.shutdown(sctx); err != nil {
		log.Error("gateway shutdown failed", "error", err)
		code = 1
	}
	// After the listeners, and before the deferred drains of usage and spend.
	jctx, jcancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer jcancel()
	var stopping sync.WaitGroup
	g.triggers.Stop(jctx)
	// Label calls of smart routing end within seconds and are billed, so they
	// are waited for before usage drains.
	g.dp.StopLabels()
	g.labels.Stop() // what still waits to be labelled is dropped; picks are written
	stopping.Add(2)
	go func() { defer stopping.Done(); bench.Stop(jctx) }()
	go func() { defer stopping.Done(); g.skills.Stop(jctx) }()
	queue.Stop(jctx)
	stopping.Wait()
	log.Info("gateway stopped")
	return code
}

// serverSettings are the changeable settings the server fixed by flag or
// environment.
func serverSettings(cfg config) map[string]string {
	out := map[string]string{}
	if cfg.SecurityChecksSet {
		out[settings.SecurityChecks] = settings.Switch(!cfg.SecurityChecksOff)
	}
	if cfg.ModelWatchSet {
		out[settings.ModelWatch] = settings.Switch(!cfg.ModelWatchOff)
	}
	if cfg.LogRetentionSet {
		out[settings.LogRetention] = strconv.Itoa(int(cfg.LogRetention / (24 * time.Hour)))
	}
	return out
}

// serverOnly lists what only the server sets, and whether it is set, never the
// values.
func serverOnly(cfg config) []admin.ServerSetting {
	return []admin.ServerSetting{
		{Name: "Data and admin ports", Env: "GW_DATA_ADDR, GW_ADMIN_ADDR", Set: cfg.DataAddr != defaultDataAddr || cfg.AdminAddr != defaultAdminAddr},
		{Name: "Database", Env: "GW_DATABASE_URL, GW_DB_PATH", Set: !cfg.DatabaseURL.IsZero() || cfg.DBPath != defaultDBPath},
		{Name: "Master key", Env: "GW_MASTER_KEY", Set: cfg.MasterKey.IsSet()},
		{Name: "Allowed private hosts", Env: netguard.EnvAllowedHosts, Set: cfg.Guard != nil},
	}
}
