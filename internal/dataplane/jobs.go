package dataplane

// What async jobs (internal/jobs, WI-61) need from the data plane. A submission
// runs the pipeline of its endpoint up to admission and keeps the budget
// reservation; the run goes through the same pipeline for real. No rule is
// written a second time for jobs, and the queue stays out of this package: the
// data plane never touches the database.

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
)

// SourceJob is the TagSource value of a request an async job made.
const SourceJob = "job"

// MaxJobRequest is the largest request a job may carry.
const MaxJobRequest = 1 << 20

var errJobZeroRetention = apiError{Status: http.StatusForbidden, Type: typePermission, Code: "zero_retention",
	Message: "This key keeps no data, so it cannot use async jobs."}

// JobEndpoint reports whether a job may name path.
func JobEndpoint(path string) bool { _, ok := jobEndpoints[path]; return ok }

var jobEndpoints = map[string]canonical.Surface{
	"/v1/chat/completions": canonical.SurfaceChatCompletions,
	"/v1/messages":         canonical.SurfaceMessages,
	"/v1/responses":        canonical.SurfaceResponses,
	"/v1/embeddings":       canonical.SurfaceEmbeddings,
}

// JobRequest is one pass of a job through the pipeline. KeyID must be a key the
// caller authenticated, or the key the job belongs to.
type JobRequest struct {
	Endpoint, KeyID, TraceID string
	// Header carries what the client's request would (x-gw-metadata and the
	// like), never its credentials.
	Header http.Header
	Body   []byte
	// Replay takes the reservation of a queued job again: budgets only, and no
	// usage event.
	Replay bool
	// Timeout is one attempt's, where the config sets none.
	Timeout time.Duration
	// Source is the gw.source tag of a RunAsKey call: "" is the playground.
	Source string
}

// JobHold is a reservation held for a queued job.
type JobHold struct {
	// Release frees it. It is safe to call more than once.
	Release func()
	// Body is the request after input guardrails: the one to keep.
	Body []byte
}

// jobCall marks a call that submits or runs a job.
type jobCall struct {
	keyID       string
	reserveOnly bool // stop after admission
	replay      bool
	judge       bool // an AI judge's question: no guardrail applies
	// forRoute marks the label call of smart routing: it takes the key's
	// budget but none of its rate, token or parallel limits.
	forRoute bool
	timeout  time.Duration
	source   string // "" = SourceJob

	body []byte         // the request after input guardrails (reserveOnly)
	held *policy.Ticket // the reservation (reserveOnly)
}

func (j *jobCall) silent() bool { return j.replay || j.held != nil }

// identify returns the calling key: the job's own for a job, else the one the
// client presented.
func (c *call) identify(snap *snapshot.Snapshot) (*snapshot.Key, bool) {
	if c.job == nil {
		return authenticate(snap, c.r.Header, c.h.now())
	}
	return liveKey(snap, c.job.keyID, c.h.now())
}

func liveKey(snap *snapshot.Snapshot, id string, now time.Time) (*snapshot.Key, bool) {
	k, ok := snap.KeyByID(id)
	if !ok || k.Disabled || (!k.ExpiresAt.IsZero() && !now.Before(k.ExpiresAt)) {
		return nil, false
	}
	return k, true
}

// hold ends a submission right after admission and keeps the reservation. It
// reports whether the pipeline must stop.
func (c *call) hold(tk *policy.Ticket) bool {
	if c.job == nil || !c.job.reserveOnly {
		return false
	}
	switch {
	case c.ev.Stream:
		tk.Release()
		c.reject(errInvalidRequest("A job cannot stream; leave 'stream' out."))
	case len(c.job.body) > MaxJobRequest:
		tk.Release()
		c.reject(apiError{Status: http.StatusRequestEntityTooLarge, Type: typeInvalidRequest, Code: "request_too_large", Message: "A job request may be at most 1 MiB."})
	default:
		c.job.held = tk
	}
	return true
}

func (c *call) budgetOnly() bool { return c.job != nil && (c.job.replay || c.job.forRoute) }

// jobTimeout gives a job's attempts longer than a waiting client gets.
func (c *call) jobTimeout(plan *router.Plan) {
	if c.job != nil && c.job.timeout > 0 {
		plan.SetAttemptTimeout(c.job.timeout)
	}
}

// ReserveJob checks a job as a direct request would be checked, up to
// admission, and returns the reservation. A refusal is written to w, in the
// endpoint's error shape, and gives nil.
func (g *Gateway) ReserveJob(ctx context.Context, w http.ResponseWriter, r JobRequest) (*JobHold, error) {
	j := &jobCall{keyID: r.KeyID, reserveOnly: true, replay: r.Replay, timeout: r.Timeout}
	if _, err := g.chat.pipeline(ctx, w, r, j); err != nil || j.held == nil {
		return nil, err
	}
	return &JobHold{Release: j.held.Release, Body: j.body}, nil
}

// RunJob runs a job's request and writes the reply to w. It returns the
// finished usage event, which has also been emitted.
func (g *Gateway) RunJob(ctx context.Context, w http.ResponseWriter, r JobRequest) (telemetry.Event, error) {
	return g.chat.pipeline(ctx, w, r, &jobCall{keyID: r.KeyID, timeout: r.Timeout})
}

// RunAsKey runs one request as a key without its bearer token, for the admin
// playground (WI-63) and benchmarks (WI-77). The reply is what the endpoint
// would answer.
func (g *Gateway) RunAsKey(ctx context.Context, w http.ResponseWriter, r JobRequest) (telemetry.Event, error) {
	source := r.Source
	if source == "" {
		source = SourcePlayground
	}
	return g.chat.pipeline(ctx, w, r, &jobCall{keyID: r.KeyID, source: source, timeout: r.Timeout})
}

// pipeline runs one job request through its endpoint's handler.
func (h *chatHandler) pipeline(ctx context.Context, w http.ResponseWriter, r JobRequest, j *jobCall) (telemetry.Event, error) {
	hr, err := http.NewRequestWithContext(context.WithValue(ctx, ctxTraceID, r.TraceID), http.MethodPost, r.Endpoint, bytes.NewReader(r.Body))
	if err != nil {
		return telemetry.Event{}, err
	}
	hr.Header = r.Header
	surface := jobEndpoints[r.Endpoint]
	c := &call{h: h, w: asStatusWriter(w), r: hr, ri: &reqInfo{}, start: h.now(), job: j, source: j.source}
	if c.source == "" {
		c.source = SourceJob
	}
	c.ev = telemetry.Event{TraceID: r.TraceID, Time: c.start.UTC(), Surface: surface,
		Outcome: telemetry.OutcomeError, UsageSource: telemetry.UsageNone}
	func() {
		defer c.finish()
		switch surface {
		case canonical.SurfaceMessages:
			c.runSurface(surfaceIngress{surface: surface, translator: messagesTranslator{}})
		case canonical.SurfaceResponses:
			c.runSurface(surfaceIngress{surface: surface, translator: responsesTranslator{}})
		case canonical.SurfaceEmbeddings:
			c.runEmbeddings()
		default:
			c.run()
		}
	}()
	return c.ev, nil
}

// Caller is an authenticated virtual key.
type Caller struct {
	OrgID, KeyID string
	// ZeroRetention means nothing of this key's requests may be kept.
	ZeroRetention bool
}

// Authenticate returns the key a request presents, or writes the 401. A policy
// that cannot be read counts as zero retention.
func (g *Gateway) Authenticate(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	h := g.chat
	snap := h.snaps.Current()
	key, ok := authenticate(snap, r.Header, h.now())
	if !ok {
		h.refuseKey(w, r, canonical.SurfaceChatCompletions)
		return Caller{}, false
	}
	reqInfoFrom(r.Context()).keyID = key.ID
	if !h.sourceAllowed(r, key) {
		writeError(w, errSourceNotAllowed)
		return Caller{}, false
	}
	// MCP tools are not model traffic: the stop leaves them, a paused key does
	// not get them.
	if key.Paused {
		writeError(w, errKeyPaused)
		return Caller{}, false
	}
	if snap.WatchAddresses() {
		h.addresses.record(key.ID, h.opts.Proxies.IP(r))
	}
	eff, err := h.policy.Resolve(snap, key)
	return Caller{OrgID: key.OrgID, KeyID: key.ID, ZeroRetention: err != nil || eff.ZeroRetention()}, true
}

// KeyUsable reports whether the key exists, is enabled and has not expired.
func (g *Gateway) KeyUsable(id string) bool {
	_, ok := liveKey(g.chat.snaps.Current(), id, g.chat.now())
	return ok
}

// WriteError writes a gateway error in the OpenAI shape.
func WriteError(w http.ResponseWriter, status int, errType, code, message string) {
	writeError(w, apiError{Status: status, Type: errType, Code: code, Message: message})
}

// HandleV1 adds a route under /v1/, behind the data plane's middleware. Call it
// before serving.
func (g *Gateway) HandleV1(pattern string, h http.HandlerFunc) { g.v1.HandleFunc(pattern, h) }

// TraceID is the id the data plane gave a request.
func TraceID(ctx context.Context) string { return traceIDFrom(ctx) }
