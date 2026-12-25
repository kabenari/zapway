// Package admin builds the HTTP handler served on the admin-plane listener:
// the probes, the versioned REST API under /api/v1 and its OpenAPI document.
package admin

import (
	"io/fs"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/health"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// Deps is everything the admin API needs. A nil Store mounts the probes only
// (used by tests that exercise the listeners, not the API).
type Deps struct {
	Ready *health.Readiness
	Store store.Store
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
	// Playground runs playground requests; nil answers 503.
	Playground PlaygroundRunner
	// PublicURL is the address clients use for the data plane, shown in the
	// playground's code snippets; "" when the operator did not set it.
	PublicURL string
	// Metrics serves GET /metrics; nil leaves the route out.
	Metrics http.Handler
	// Logs reads the request log; nil means this deployment has no sink.
	Logs LogReader
}

// Options are the admin tunables. Zero values mean the default.
type Options struct {
	// MaxBodyBytes limits request bodies. Default 1 MiB (the largest
	// legitimate body is a 64 KiB credential).
	MaxBodyBytes int64
}

// api holds the resolved dependencies shared by every handler.
type api struct {
	st       store.Store
	cipher   *secrets.Cipher
	reg      *provider.Registry
	sessions *auth.Sessions
	hasher   *auth.Hasher
	throttle *auth.Throttle
	log      *slog.Logger
	maxBody  int64
	now      func() time.Time

	// userWrites serialises user changes, so two admins cannot demote each
	// other past the last-admin check.
	userWrites sync.Mutex

	playground PlaygroundRunner
	publicURL  string
	logs       LogReader
}

// NewHandler returns the admin-plane handler.
func NewHandler(d Deps) http.Handler {
	if d.Ready == nil {
		d.Ready = health.NewReadiness()
	}
	mux := http.NewServeMux()
	health.Register(mux, d.Ready)
	if d.Metrics != nil {
		mux.Handle("GET /metrics", d.Metrics) // admin plane only; it guards itself
	}
	if d.Store == nil {
		return mux
	}
	a := &api{st: d.Store, cipher: d.Cipher, reg: d.Providers, sessions: d.Sessions,
		hasher: d.Hasher, throttle: d.Throttle, log: d.Logger, maxBody: d.Options.MaxBodyBytes, now: d.Now}
	a.playground, a.publicURL, a.logs = d.Playground, d.PublicURL, d.Logs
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
	mux.Handle("/api/", a.chain(a.apiMux()))
	ui := d.UI
	if ui == nil {
		ui = embeddedUI()
	}
	uh := newUIHandler(ui, a.log)
	if !uiBuilt(uh) {
		a.log.Warn("admin ui is not built into this binary; run make build-ui")
	}
	mux.Handle("/", uh)
	return mux
}
