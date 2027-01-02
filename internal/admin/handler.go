// Package admin builds the HTTP handler served on the admin-plane listener:
// the probes, the versioned REST API under /api/v1 and its OpenAPI document.
package admin

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/clientaddr"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/health"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/reqtypes"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/skilltrigger"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// Deps is everything the admin API needs. A nil Store mounts the probes only
// (used by tests that exercise the listeners, not the API).
type Deps struct {
	// SelfTest is this gateway's data plane, for the security self-test.
	SelfTest SelfTestTarget
	Ready    *health.Readiness
	Store    store.Store
	// Cipher encrypts provider credentials. It is nil when GW_MASTER_KEY is
	// unset: credential writes then return 409 master_key_not_configured.
	Cipher    *secrets.Cipher
	Providers *provider.Registry // nil means provider.Default()
	Sessions  *auth.Sessions     // nil means a default table
	Hasher    *auth.Hasher       // nil means a default hasher
	Throttle  *auth.Throttle     // nil means a default throttle
	Logger    *slog.Logger       // nil discards
	Options   Options
	// UI is the built single-page app, rooted at index.html. Nil means the build
	// embedded from internal/admin/dist. Tests inject an fstest.MapFS.
	UI  fs.FS
	Now func() time.Time // tests only; default time.Now
	// ProviderUsage reads how much of each provider limit is used; nil shows
	// the stored spend and no traffic.
	ProviderUsage ProviderUsageReader
	// Playground runs playground requests; nil answers 503.
	Playground PlaygroundRunner
	// Benchmarks prices benchmarks and checks their keys; nil answers 503.
	Benchmarks benchmark.Gateway
	// RequestTypes labels requests (WI-87); nil answers its paid calls 503.
	RequestTypes *reqtypes.Worker
	// SkillRuns queues and reads skill runs; nil answers 503.
	SkillRuns *skillrun.Runner
	// SkillTriggers starts skills by themselves; nil answers 503.
	SkillTriggers *skilltrigger.Engine
	// MCP tries MCP tools for the playground; nil answers 503.
	MCP MCPRunner
	// PublicURL is the address clients use for the data plane, shown in the
	// playground's code snippets; "" when the operator did not set it.
	PublicURL string
	// Pricing prices a model test; nil leaves only per-model overrides.
	Pricing *pricing.Catalog
	// Metrics serves GET /metrics; nil leaves the route out.
	Metrics http.Handler
	// Logs reads the request log; nil means this deployment has no sink.
	Logs LogReader
	// Security reports on the security checks; nil means they are off.
	Security SecurityChecks
	// ModelWatch says whether this deployment runs the model watch.
	ModelWatch bool
	// Alerts checks, saves and tries alert channels; nil makes one over Store,
	// Cipher and Guard that sends nothing by itself.
	Alerts *alerts.Hub
	// Settings are the changeable instance settings; nil reads Store with none
	// fixed by the server.
	Settings *settings.Settings
	// Retention previews request log deletion; nil means there is no log.
	Retention LogRetention
	// ServerSettings lists what only the server sets.
	ServerSettings []ServerSetting
	// Sleep waits out a login delay; tests only. Nil means a real timer.
	Sleep func(context.Context, time.Duration) error
	// Guard decides which provider addresses are accepted and dialled. Nil
	// means one that allows no private or loopback host.
	Guard *netguard.Guard
	// Proxies are the proxies whose forwarding headers count; nil trusts none.
	Proxies *clientaddr.Proxies
	// AdminURL is the address people use for this UI, for reset links; with
	// Mailer it turns "forgot password" on.
	AdminURL string
	Mailer   Mailer
	// Background runs work that outlives its request; nil starts a goroutine.
	Background func(func())
	// Checks checks and tries the outside checks of guardrails; nil makes one
	// over Guard, without an AI judge.
	Checks *guardcheck.Runner
}

// Options are the admin tunables. Zero values mean the default.
type Options struct {
	// MaxBodyBytes limits request bodies. Default 1 MiB (the largest
	// legitimate body is a 64 KiB credential).
	MaxBodyBytes int64
}

// defaultGuard is used when Deps.Guard is nil. Tests replace it so they can
// reach loopback fakes.
var defaultGuard = &netguard.Guard{}

const upstreamConnectTimeout = 10 * time.Second

// api holds the resolved dependencies shared by every handler.
type api struct {
	guard    *netguard.Guard
	upstream *http.Client // guarded; every adapter call the admin API makes
	st       store.Store
	cipher   *secrets.Cipher
	reg      *provider.Registry
	sessions *auth.Sessions
	hasher   *auth.Hasher
	throttle *auth.Throttle
	log      *slog.Logger
	maxBody  int64
	now      func() time.Time
	pricing  *pricing.Catalog // nil is usable

	// userWrites serialises user changes, so two admins cannot demote each
	// other past the last-admin check.
	userWrites sync.Mutex
	// auditPruned is when old audit events were last removed (Unix ns).
	auditPruned atomic.Int64

	sleep func(context.Context, time.Duration) error

	providerUsage ProviderUsageReader
	playground    PlaygroundRunner
	benchmarks    benchmark.Gateway
	mcp           MCPRunner
	skillRuns     *skillrun.Runner
	triggers      *skilltrigger.Engine
	publicURL     string
	logs          LogReader
	security      SecurityChecks
	modelWatch    bool
	requestTypes  *reqtypes.Worker
	alerts        *alerts.Hub
	settings      *settings.Settings
	retention     LogRetention
	serverOnly    []ServerSetting
	checks        *guardcheck.Runner

	selfTarget  SelfTestTarget
	self        http.Handler // this admin handler, for the self-test
	hasMetrics  bool
	selfTesting sync.Mutex

	proxies      *clientaddr.Proxies
	adminURL     string
	mailer       Mailer
	background   func(func())
	codeThrottle *auth.Throttle // wrong second-factor codes
	resetByAddr  *limiter
	resetByUser  *limiter
	resetSlots   chan struct{}
}

// NewHandler returns the admin-plane handler.
func NewHandler(d Deps) http.Handler {
	if d.Ready == nil {
		d.Ready = health.NewReadiness()
	}
	mux := http.NewServeMux()
	health.Register(mux, d.Ready)
	if d.Metrics != nil {
		mux.Handle("GET /metrics", singleAuthorization(d.Metrics)) // admin plane only; it guards itself
	}
	if d.Store == nil {
		return mux
	}
	a := newAPI(d)
	mux.Handle("/api/", a.chain(singleAuthorization(a.apiMux())))
	ui := d.UI
	if ui == nil {
		ui = embeddedUI()
	}
	uh := newUIHandler(ui, a.log)
	if !uiBuilt(uh) {
		a.log.Warn("admin ui is not built into this binary; run make build-ui")
	}
	mux.Handle("/", uh)
	a.hasMetrics = d.Metrics != nil
	a.self = a.hsts(mux)
	return a.self
}

// newAPI resolves d's defaults.
func newAPI(d Deps) *api {
	a := &api{st: d.Store, cipher: d.Cipher, reg: d.Providers, sessions: d.Sessions,
		hasher: d.Hasher, throttle: d.Throttle, log: d.Logger, maxBody: d.Options.MaxBodyBytes, now: d.Now}
	a.mcp = d.MCP
	a.selfTarget = d.SelfTest
	a.skillRuns, a.triggers = d.SkillRuns, d.SkillTriggers
	a.providerUsage = d.ProviderUsage
	a.playground, a.publicURL, a.logs, a.security = d.Playground, d.PublicURL, d.Logs, d.Security
	a.benchmarks = d.Benchmarks
	a.requestTypes = d.RequestTypes
	a.pricing = d.Pricing
	if a.guard = d.Guard; a.guard == nil {
		a.guard = defaultGuard
	}
	if a.checks = d.Checks; a.checks == nil {
		a.checks = guardcheck.NewRunner(guardcheck.Options{Guard: a.guard})
	}
	if a.sleep = d.Sleep; a.sleep == nil {
		a.sleep = sleepContext
	}
	a.upstream = &http.Client{Transport: a.guard.Transport(upstreamConnectTimeout)}
	if a.reg == nil {
		a.reg = provider.Default()
	}
	if a.sessions == nil {
		a.sessions = auth.NewSessions(auth.SessionOptions{Now: d.Now})
	}
	if a.hasher == nil {
		a.hasher = auth.NewHasher(auth.HasherOptions{})
	}
	if a.throttle == nil {
		a.throttle = auth.NewThrottle(auth.ThrottleOptions{Now: d.Now})
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	if a.maxBody <= 0 {
		a.maxBody = defaultMaxBodyBytes
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.modelWatch = d.ModelWatch
	a.proxies, a.adminURL, a.mailer = d.Proxies, d.AdminURL, d.Mailer
	a.codeThrottle = auth.NewThrottle(auth.ThrottleOptions{Now: d.Now})
	a.resetByAddr = newLimiter(resetPerAddr, resetWindow)
	a.resetByUser = newLimiter(1, resetCooldown)
	a.resetSlots = make(chan struct{}, resetSenders)
	if a.background = d.Background; a.background == nil {
		a.background = func(f func()) { go f() }
	}
	if a.alerts = d.Alerts; a.alerts == nil {
		a.alerts = alerts.NewHub(alerts.HubOptions{Store: d.Store, Cipher: d.Cipher, Guard: a.guard, Logger: a.log})
	}
	if a.settings = d.Settings; a.settings == nil {
		a.settings = settings.New(d.Store, nil, a.log)
	}
	a.retention, a.serverOnly = d.Retention, d.ServerSettings
	return a
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// hsts tells a browser that reached the admin plane over HTTPS to keep doing
// so. It says nothing over plain HTTP, which browsers would ignore.
func (a *api) hsts(next http.Handler) http.Handler {
	public := strings.HasPrefix(strings.ToLower(a.adminURL), "https://")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public || a.proxies.HTTPS(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}
