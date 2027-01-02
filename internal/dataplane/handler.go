// Package dataplane builds the HTTP handler served on the data-plane listener:
// probes, the middleware chain and the ingress surfaces.
package dataplane

import (
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/cache"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/clientaddr"
	"github.com/zapway/zapway/internal/credpool"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/headroom"
	"github.com/zapway/zapway/internal/health"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// SnapshotSource yields the current config snapshot. *snapshot.Holder
// satisfies it.
type SnapshotSource interface{ Current() *snapshot.Snapshot }

// Options are the data-plane tunables. Zero values mean the default.
type Options struct {
	RequestTimeout      time.Duration // default 30s: non-stream call, and time to first frame on streams
	ConnectTimeout      time.Duration // default 10s: dial and TLS handshake
	MaxBodyBytes        int64         // default 20 MiB
	MaxIdleConnsPerHost int           // default 32
	BodyReadTimeout     time.Duration // default 60s: receiving the whole request body
	// CredentialPool tunes the per-provider credential pools. Zero means the
	// credpool defaults; Now defaults to Deps.Now. Provider and Logger are set
	// per target and any value here is overwritten.
	CredentialPool credpool.Options
	// Proxies are the proxies whose X-Forwarded-For counts; nil trusts none.
	Proxies *clientaddr.Proxies
	// Guard decides which upstream addresses may be dialled. Nil means one
	// that allows no private or loopback host.
	Guard *netguard.Guard
}

// defaultGuard is used when Options.Guard is nil. Tests replace it so they can
// reach loopback fakes.
var defaultGuard = &netguard.Guard{}

// Defaults applied to zero Options fields.
const (
	defaultRequestTimeout      = 30 * time.Second
	defaultConnectTimeout      = 10 * time.Second
	defaultMaxBodyBytes        = 20 << 20
	defaultMaxIdleConnsPerHost = 32
	defaultBodyReadTimeout     = 60 * time.Second
)

func (o Options) withDefaults() Options {
	if o.Guard == nil {
		o.Guard = defaultGuard
	}
	if o.RequestTimeout <= 0 {
		o.RequestTimeout = defaultRequestTimeout
	}
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = defaultConnectTimeout
	}
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = defaultMaxBodyBytes
	}
	if o.MaxIdleConnsPerHost <= 0 {
		o.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	}
	if o.BodyReadTimeout <= 0 {
		o.BodyReadTimeout = defaultBodyReadTimeout
	}
	return o
}

// Deps is everything the data plane needs. A nil Logger discards, a nil Usage
// is telemetry.NopSink, a nil Snapshots is an empty holder (every key is
// unknown) and a nil Providers is provider.Default().
type Deps struct {
	Ready     *health.Readiness
	Snapshots SnapshotSource
	Providers *provider.Registry
	Usage     telemetry.Sink
	Pricing   *pricing.Catalog // nil: no catalogue; only per-model overrides price
	// Admitter enforces rate limits and budgets. nil builds an in-memory one
	// with no spend writer, which admits everything while no limits or budgets
	// are configured.
	Admitter *policy.Admitter
	// Health is the circuit breaker. nil means a router.Breaker.
	Health router.Health
	// Affinity is the /v1/responses affinity table (D2). nil keeps one in
	// memory only.
	Affinity *affinity.Table
	// GuardrailHits counts the named guardrails that matched; nil counts nothing.
	GuardrailHits GuardrailCounter
	// Labeller takes the requests picked for request type labelling; nil
	// labels none.
	Labeller Labeller
	// Picks takes how smart configs routed requests; nil records none.
	Picks PickSink
	// Headroom is what headroom configs pick by (WI-86). nil builds one from
	// the admitter and the reply headers, with no commitments.
	Headroom *headroom.Tracker
	// Rand picks the share of requests labelled and of conversations routed by a
	// smart config, as math/rand/v2.IntN; tests only.
	Rand    func(n int) int
	Logger  *slog.Logger
	Options Options
	Now     func() time.Time // tests only; default time.Now
}

// methodNotAllowed answers a known route called with the wrong method: a 405
// with the Allow header listing the accepted methods.
func methodNotAllowed(allowed ...string) http.HandlerFunc {
	allow := strings.Join(allowed, ", ")
	use := "Use " + strings.Join(allowed, " or ") + " for this endpoint."
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", allow)
		writeError(w, apiError{Status: http.StatusMethodNotAllowed, Type: typeInvalidRequest, Code: "method_not_allowed", Message: use})
	}
}

// Gateway is the data plane: its HTTP handler and the in-process playground
// runner. Both use the same chat pipeline, so rate limits, budgets, provider
// targets and credential pools are shared.
type Gateway struct {
	chat    *chatHandler
	handler http.Handler
	v1      *http.ServeMux
	mux     *http.ServeMux
	wrap    func(http.Handler) http.Handler
}

// Handler returns the data-plane HTTP handler.
func (g *Gateway) Handler() http.Handler { return g.handler }

// NewHandler returns the data-plane handler: probes outside the middleware
// chain, and /v1/ routes inside it.
func NewHandler(d Deps) http.Handler { return New(d).Handler() }

// Admitter is what enforces and counts the limits of this data plane.
func (g *Gateway) Admitter() *policy.Admitter { return g.chat.adm }

// New builds the data plane.
func New(d Deps) *Gateway {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.Ready == nil {
		d.Ready = health.NewReadiness()
	}
	if d.Usage == nil {
		d.Usage = telemetry.NopSink{}
	}
	if d.Snapshots == nil {
		d.Snapshots = snapshot.NewHolder()
	}
	if d.Providers == nil {
		d.Providers = provider.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Admitter == nil {
		d.Admitter = policy.NewAdmitter(policy.AdmitterOptions{Now: d.Now})
	}
	if d.Health == nil {
		d.Health = router.NewBreaker(router.BreakerOptions{Now: d.Now, Logger: d.Logger})
	}
	if d.Affinity == nil {
		d.Affinity = affinity.New(affinity.Options{Logger: d.Logger, Now: d.Now})
	}
	if d.Rand == nil {
		d.Rand = rand.IntN
	}
	if d.Headroom == nil {
		d.Headroom = headroom.New(headroom.Options{Limits: d.Admitter, Now: d.Now, Logger: d.Logger})
	}
	opts := d.Options.withDefaults()
	if opts.CredentialPool.Now == nil {
		opts.CredentialPool.Now = d.Now
	}

	chat := &chatHandler{
		snaps:   d.Snapshots,
		targets: newTargets(d.Providers, opts, d.Logger),
		usage:   d.Usage,
		opts:    opts,
		now:     d.Now,
		pricing: d.Pricing,
		log:     d.Logger,
		policy:  policy.NewEngine(),
		router:  router.New(router.Options{Health: d.Health, DefaultTimeout: opts.RequestTimeout, Logger: d.Logger, Signals: d.Headroom}),
		adm:     d.Admitter,
		cache:   cache.NewMemory(cache.Options{Now: d.Now}),

		affinity:  d.Affinity,
		wrongKeys: newWrongKeys(d.Now),
		addresses: &Addresses{now: d.Now},
		guardHits: d.GuardrailHits,
		labeller:  d.Labeller,
		rand:      d.Rand,
		smart: &smartState{convs: newConversations(d.Now), picks: d.Picks, slots: make(chan struct{}, maxLabelCalls),
			health: router.NewBreaker(router.BreakerOptions{Now: d.Now, Logger: d.Logger})},
	}
	chat.targets.watch = d.Headroom.Transport

	v1 := http.NewServeMux()
	v1.HandleFunc("POST /v1/chat/completions", chat.serve)
	v1.HandleFunc("/v1/chat/completions", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/messages", chat.serveSurface(surfaceIngress{surface: canonical.SurfaceMessages, translator: messagesTranslator{}}))
	v1.HandleFunc("/v1/messages", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/messages/count_tokens", chat.serveCountTokens)
	v1.HandleFunc("/v1/messages/count_tokens", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/responses", chat.serveSurface(surfaceIngress{surface: canonical.SurfaceResponses, translator: responsesTranslator{}}))
	v1.HandleFunc("/v1/responses", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/embeddings", chat.serveEmbeddings)
	v1.HandleFunc("/v1/embeddings", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/audio/speech", chat.serveSpeech)
	v1.HandleFunc("/v1/audio/speech", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/audio/transcriptions", chat.serveTranscription)
	v1.HandleFunc("/v1/audio/transcriptions", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("POST /v1/decisions", chat.serveDecision)
	v1.HandleFunc("/v1/decisions", methodNotAllowed(http.MethodPost))
	v1.HandleFunc("GET /v1/models", chat.serveModels) // HEAD is served by the same pattern
	v1.HandleFunc("/v1/models", methodNotAllowed(http.MethodGet, http.MethodHead))
	v1.HandleFunc("/v1/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, apiError{Status: http.StatusNotFound, Type: typeInvalidRequest, Code: "not_found", Message: "Unknown API route."})
	})

	mux := http.NewServeMux()
	health.Register(mux, d.Ready) // outside the chain: probes are not request-logged
	wrap := func(h http.Handler) http.Handler {
		return chain(singleAuthorization(h), d.Logger, d.Now, opts.MaxBodyBytes, opts.BodyReadTimeout)
	}
	mux.Handle("/v1/", wrap(v1))
	g := &Gateway{chat: chat, handler: mux, v1: v1, mux: mux, wrap: wrap}
	chat.checker = guardcheck.NewRunner(guardcheck.Options{Guard: opts.Guard, Judge: g.Judge})
	return g
}

// WrongKeys is the count of refused keys.
func (g *Gateway) WrongKeys() *WrongKeys { return g.chat.wrongKeys }
