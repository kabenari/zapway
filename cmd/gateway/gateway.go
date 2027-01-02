package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/health"
	"github.com/zapway/zapway/internal/mcp"
	"github.com/zapway/zapway/internal/reqtypes"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/skilltrigger"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/internal/tools"
)

// gateway owns the two listeners and their lifecycle.
type gateway struct {
	dp       *dataplane.Gateway
	mcp      *mcp.Gateway
	skills   *skillrun.Runner
	calls    *dataplane.CallCounter
	triggers *skilltrigger.Engine
	labels   *reqtypes.Worker // request type labelling and route picks; started by main
	cfg      config
	log      *slog.Logger
	ready    *health.Readiness
	data     *http.Server
	admin    *http.Server
	dataLn   net.Listener
	adminLn  net.Listener
	failed   chan error // cap 2, at most one send per server, so Serve goroutines never block
	wg       sync.WaitGroup
}

// newGateway builds handlers and servers. It opens no sockets. deps and adm
// carry the two planes' collaborators; newGateway sets Ready on both and
// defaults their loggers.
func newGateway(cfg config, log *slog.Logger, deps dataplane.Deps, adm admin.Deps) *gateway {
	ready := health.NewReadiness()
	deps.Ready = ready
	if deps.Logger == nil {
		deps.Logger = log
	}
	adm.Ready = ready
	if deps.Options.Guard == nil {
		deps.Options.Guard = cfg.Guard
	}
	if adm.Guard == nil {
		adm.Guard = cfg.Guard
	}
	if adm.Logger == nil {
		adm.Logger = log
	}
	calls := &dataplane.CallCounter{} // counts for skill triggers
	if deps.Usage == nil {
		deps.Usage = telemetry.NopSink{}
	}
	deps.Usage = calls.Sink(deps.Usage)
	var labels *reqtypes.Worker
	if adm.Store != nil && deps.Snapshots != nil && deps.Labeller == nil {
		labels = reqtypes.New(reqtypes.Options{Store: adm.Store, Snapshots: deps.Snapshots, Logger: deps.Logger})
		deps.Labeller, adm.RequestTypes = labels, labels
		if deps.Picks == nil {
			deps.Picks = labels
		}
	}
	dp := dataplane.New(deps) // one instance serves :8080 and the playground
	if adm.ProviderUsage == nil {
		adm.ProviderUsage = dp.Admitter()
	}
	if adm.SelfTest == nil {
		adm.SelfTest = dp
	}
	if labels != nil {
		labels.SetGateway(dp)
	}
	if adm.Playground == nil {
		adm.Playground = dp
	}
	if adm.Checks == nil {
		adm.Checks = dp.Checks()
	}
	if adm.Benchmarks == nil {
		adm.Benchmarks = dp
	}
	mcpGateway := mcp.New(dp, deps.Options.Guard, deps.Logger) // /mcp and the playground
	if adm.MCP == nil {
		adm.MCP = mcpGateway
	}
	if adm.PublicURL == "" {
		adm.PublicURL = cfg.PublicURL
	}
	catalog := tools.New(tools.Config{Store: adm.Store, Cipher: adm.Cipher, Gateway: dp, MCP: mcpGateway,
		Guard: deps.Options.Guard, Pricing: adm.Pricing, Logger: deps.Logger})
	// Skill runs are started by main, which also stops them.
	var triggers *skilltrigger.Engine
	runner := skillrun.New(skillrun.Config{Store: adm.Store, Cipher: adm.Cipher, Gateway: dp, Tools: catalog, Logger: deps.Logger,
		Compare:  admin.NewComparer(adm),
		Finished: func(run store.SkillRun) { triggers.Finished(run) }})
	triggers = skilltrigger.New(skilltrigger.Config{Store: adm.Store, Cipher: adm.Cipher, Gateway: dp, Queue: runner,
		Calls: calls, Pricing: adm.Pricing, Logger: deps.Logger})
	if adm.SkillTriggers == nil {
		adm.SkillTriggers = triggers
	}
	if adm.SkillRuns == nil {
		adm.SkillRuns = runner
	}
	errLog := slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	return &gateway{
		cfg:      cfg,
		log:      log,
		ready:    ready,
		dp:       dp,
		mcp:      mcpGateway,
		skills:   runner,
		calls:    calls,
		triggers: triggers,
		labels:   labels,
		// No ReadTimeout or WriteTimeout on the data plane: streaming
		// responses must not be cut by a server-wide write deadline.
		data: &http.Server{
			Handler:           dp.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    1 << 20,
			ErrorLog:          errLog,
		},
		admin: &http.Server{
			Handler:           admin.NewHandler(adm),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    1 << 20,
			ErrorLog:          errLog,
		},
		failed: make(chan error, 2),
	}
}

// start binds both listeners, launches the Serve goroutines, then marks the
// gateway ready. It does not block. Both binds happen before anything serves,
// so a port conflict never leaves a half-started process.
func (g *gateway) start() error {
	var lc net.ListenConfig
	dataLn, err := lc.Listen(context.Background(), "tcp", g.cfg.DataAddr)
	if err != nil {
		return fmt.Errorf("listen data plane: %w", err)
	}
	adminLn, err := lc.Listen(context.Background(), "tcp", g.cfg.AdminAddr)
	if err != nil {
		_ = dataLn.Close()
		return fmt.Errorf("listen admin plane: %w", err)
	}
	g.dataLn, g.adminLn = dataLn, adminLn

	g.wg.Add(2)
	go g.serve(g.data, dataLn)
	go g.serve(g.admin, adminLn)
	g.ready.SetReady(true)
	return nil
}

func (g *gateway) serve(srv *http.Server, ln net.Listener) {
	defer g.wg.Done()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		g.failed <- fmt.Errorf("serve %s: %w", ln.Addr(), err)
	}
}

// shutdown flips readiness to not-ready first, so load balancers see 503 on
// /readyz while in-flight requests drain. It then shuts both servers down,
// force-closing any that miss the ctx deadline, and waits for the Serve
// goroutines to exit.
func (g *gateway) shutdown(ctx context.Context) error {
	g.ready.SetReady(false)
	var errs []error
	for _, srv := range []*http.Server{g.data, g.admin} {
		if err := srv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
			_ = srv.Close()
		}
	}
	g.wg.Wait()
	return errors.Join(errs...)
}

// dataAddr returns the resolved data-plane address (useful with ":0").
func (g *gateway) dataAddr() string { return g.dataLn.Addr().String() }

// adminAddr returns the resolved admin-plane address (useful with ":0").
func (g *gateway) adminAddr() string { return g.adminLn.Addr().String() }
