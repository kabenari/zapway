package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/cache"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// x-gw-metadata limits (plan Risk 11).
const (
	maxMetadataKeys     = 16
	maxMetadataKeyLen   = 64
	maxMetadataValueLen = 256
)

// chatHandler serves POST /v1/chat/completions.
type chatHandler struct {
	snaps   SnapshotSource
	targets *targets
	usage   telemetry.Sink
	opts    Options
	now     func() time.Time
	pricing *pricing.Catalog // nil: only a per-model override can price a model
	policy  *policy.Engine
	router  *router.Router
	adm     *policy.Admitter
	cache   *cache.Memory
	// affinity says which target holds a stored /v1/responses reply (D2).
	affinity *affinity.Table
	log      *slog.Logger
	// guardHits counts the named guardrails that matched; nil counts nothing.
	wrongKeys *WrongKeys
	addresses *Addresses
	guardHits GuardrailCounter
	// checker runs the outside checks of guardrails.
	checker *guardcheck.Runner
	// labeller takes the requests to label; nil labels none. rand picks them.
	labeller Labeller
	rand     func(n int) int
	// smart is what smart routing keeps between requests.
	smart *smartState
	// unpriced dedupes the "model has no price" warning, one per
	// (provider type, upstream id). Its keys are bounded by the models in the
	// config.
	unpriced sync.Map
	// invalidAliases dedupes the model-list warning for an alias whose config is
	// invalid, one per snapshot and config id.
	invalidAliases invalidAliasWarned
}

// call is the per-request state shared by the helpers below.
type call struct {
	h     *chatHandler
	w     *statusWriter
	r     *http.Request
	ev    telemetry.Event
	ri    *reqInfo
	start time.Time

	// rates and priced are resolved once the model is known (in-memory only).
	rates  pricing.Rates
	priced bool
	// unit is how this request is metered; the zero value is tokens.
	unit pricing.Unit
	// providerType and upstreamID name the model for the unpriced warning.
	providerType, upstreamID string

	// ticket is the admission reservation. It is nil until Admit succeeds; a
	// nil ticket's methods do nothing.
	ticket *policy.Ticket
	// release frees the key's parallel-request slot; nil until one is taken.
	release func()
	// providerHold is the winning attempt's reservation against provider limits.
	providerHold *policy.ProviderHold
	// clamp is the strict-mode output cap applied to every attempt; 0 for none.
	clamp int
	// contacted is true once an attempt has started, so a request that ends
	// without usage still counts against the rate limits.
	contacted bool
	// maybeBilled is true once a decision try may have been billed.
	maybeBilled bool
	// source tags the usage event with where an in-process request came from
	// (TagSource); "" for a request from the data-plane listener.
	source string
	// capture is true when policy allows this request's bodies to be logged;
	// reqBody is the request as received, held only then.
	capture bool
	reqBody []byte
	// guard is the key's content rules, nil for none; verdict is the strongest
	// thing they did, for the usage event.
	guard   *guardrails.Set
	checks  *guardcheck.Checks // the key's outside checks, nil for none
	verdict string
	hits    hitSet // the named guardrails that matched
	// stored is where this request's response will live, when the provider
	// stores it; nil otherwise.
	stored *affinity.Entry
	// cacheAt is where the reply is to be cached; nil means nowhere.
	cacheAt  *cache.Key
	cacheTTL time.Duration

	// job is set when this call submits or runs an async job (WI-61).
	job *jobCall
	// labelBody is the request of one picked to be labelled (WI-87), nil
	// otherwise.
	labelBody        []byte
	serviceAccountID string
	// saver answers a headroom config's saver question.
	saver saverState
	// rawBody is a chat request as received, after input guardrails; smart is
	// the routing of a smart config, nil for any other request.
	rawBody []byte
	smart   *smartCall
	// attemptErr is how the latest decision try ended.
	attemptErr error
}

// serve handles one chat completion request: authenticate, decode, resolve a
// single target, call it, and relay the response. It reads only the in-memory
// snapshot; exactly one usage event is emitted on every exit path.
func (h *chatHandler) serve(w http.ResponseWriter, r *http.Request) {
	c := &call{h: h, w: asStatusWriter(w), r: r, ri: reqInfoFrom(r.Context()), start: h.now()}
	c.ev = telemetry.Event{
		TraceID:     traceIDFrom(r.Context()),
		Time:        c.start.UTC(),
		Surface:     canonical.SurfaceChatCompletions,
		Outcome:     telemetry.OutcomeError,
		UsageSource: telemetry.UsageNone,
	}
	defer c.finish()
	c.run()
}

// finish records the final status and emits the event and request-log fields.
func (c *call) finish() {
	if c.release != nil {
		defer c.release()
	}
	c.countGuard()
	// A submission that was accepted is not a request yet: the run is.
	if c.job != nil && c.job.silent() {
		return
	}
	c.providerHold.Abandon()
	// Both are no-ops after Settle. They cover every exit that had no usage: an
	// upstream error before the first byte, a non-stream disconnect, a
	// stream-open timeout, and a panic (finish is deferred). Once a provider was
	// contacted only the money is refunded; the RPM and TPM charge stays.
	if c.contacted {
		c.ticket.Abandon()
	} else {
		c.ticket.Release()
	}
	c.ev.Status = c.w.status
	if c.ev.Outcome == telemetry.OutcomeClientClosed {
		c.ev.Status = 0
	}
	c.ev.Latency = c.h.now().Sub(c.start)
	c.tagVerdict()
	if c.source != "" {
		// Added after routing, so config conditions never see it. The request's
		// map is not mutated.
		tags := make(map[string]string, len(c.ev.Tags)+1)
		maps.Copy(tags, c.ev.Tags)
		tags[TagSource] = c.source
		c.ev.Tags = tags
	}
	c.ri.outcome = string(c.ev.Outcome)
	c.ri.usageSource = string(c.ev.UsageSource)
	c.ri.inTokens, c.ri.outTokens = c.ev.Usage.PromptTokens, c.ev.Usage.CompletionTokens
	c.attachTrace()
	c.h.usage.Emit(c.ev)
	c.offerLabel()
	c.offerPick()
}

// reject writes a gateway-originated error and records it.
func (c *call) reject(e apiError) {
	c.ev.ErrorKind = e.Code
	c.ev.LimitRejected = e.limit
	writeErrorFor(c.w, c.ev.Surface, e)
}

// derefInt returns *p, or 0 for nil.
func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// applyClamp sets the upstream output limit to n tokens, in the field the
// request used (max_completion_tokens, else max_tokens). It stores a fresh
// pointer and never writes through the one shared with the caller's request.
func applyClamp(up, req *canonical.ChatRequest, n int) {
	v := n
	if req.MaxCompletionTokens != nil {
		up.MaxCompletionTokens = &v
		return
	}
	up.MaxTokens = &v
}

func (c *call) run() {
	// Authenticate and resolve the access policy before reading the body.
	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}

	raw, apiErr := readBody(c.r.Body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	raw, ok = c.guardInput(eff, raw)
	if !ok {
		return
	}
	c.pickForLabel(snap, key, eff, raw)
	c.rawBody = raw
	req, apiErr := decodeChat(raw)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	c.ev.Stream = req.Stream
	c.ri.stream = req.Stream

	tags, ok := c.metadataAndModel(eff, req.Model)
	if !ok {
		return
	}
	c.execute(snap, key, eff, req, tags)
}

// execute routes, admits and runs a request whose identity, metadata and
// requested model have passed. The data-plane listener and the playground both
// end here, so they cannot drift.
func (c *call) execute(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, req *canonical.ChatRequest, tags map[string]string) {
	in := c.routeInput(snap, key, eff, tags, req.Stream, c.h.checkLeaf(snap, provider.CapChat, req.Stream))
	smart := c.smartRoute(snap, key, req.Model, in)
	if smart != nil {
		// Every target at first: admission is priced at the dearest.
		in.Smart = smart.AllTargets()
	}
	plan, err := c.h.router.Resolve(snap, key, req.Model, in)
	if err != nil {
		c.routeFailed(err, key.OrgID, req.Model)
		return
	}
	req = c.filterChat(eff, req)
	promptBytes := len(canonical.ViewFromChat(req).Text())

	// Admission (D3): RPM and TPM buckets, then one budget reservation priced at
	// the most expensive usable target. It runs once per request, after the
	// in-memory resolve and before any upstream call, so a request rejected above
	// consumed nothing and retries and fallbacks never take a second RPM token.
	rates, providers, maxOutput := c.h.planPricing(plan)
	tk, err := c.h.adm.Admit(policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff,
		Rates: rates, Providers: providers,
		InputTokens: estimateTokens(promptBytes), ModelMaxOutput: maxOutput,
		BudgetOnly:      c.budgetOnly(),
		RequestedOutput: derefInt(req.OutputLimit()), Choices: derefInt(req.N),
	})
	if err != nil {
		c.reject(quotaError(c.ev.Surface, err))
		return
	}
	if c.hold(tk) {
		return
	}
	c.ticket = tk
	// Route again without the providers whose budget is used up, so weights,
	// rotation and failover only see the rest.
	if spent := tk.SpentProviders(); len(spent) > 0 {
		in.Check = withoutProviders(in.Check, spent)
		if plan, err = c.h.router.Resolve(snap, key, req.Model, in); err != nil {
			c.routeFailed(err, key.OrgID, req.Model)
			return
		}
	}
	if n := tk.ClampedOutput(); n > 0 {
		c.clamp = n
		c.w.Header().Add(headerWarning, "max_tokens_clamped")
	}
	if smart != nil {
		body := c.smartChatBody(req)
		if plan, err = c.routeSmart(snap, key, eff, req.Model, in, plan, smart, smartRequest{surface: canonical.SurfaceChatCompletions,
			body: body, promptBytes: promptBytes + toolBytes(body), tags: tags}); err != nil {
			c.routeFailed(err, key.OrgID, req.Model)
			return
		}
	}
	if !req.Stream && c.serveCachedChat(snap, key, eff, plan, req) {
		c.smartServed(nil)
		return
	}

	// One attempt: the shallow copy carries the leaf's upstream id and the
	// clamp. Adapters never mutate the request (WI-5), so sharing is safe.
	var (
		resp   *canonical.ChatResponse
		stream canonical.Stream
	)
	attempt := func(ctx context.Context, l *router.Leaf) error {
		c.bindLeaf(l)
		tg := c.h.targets.get(snap, l.Provider)
		up := *req
		up.Model = l.Model.UpstreamID
		if c.clamp > 0 {
			applyClamp(&up, req, c.clamp)
		}
		var err error
		if req.Stream {
			stream, err = tg.p.ChatStream(ctx, &up)
		} else {
			resp, err = tg.p.Chat(ctx, &up)
		}
		return err
	}
	c.jobTimeout(plan)
	res, err := c.h.router.Run(c.r.Context(), plan, c.watched(plan, c.limited(snap, nil, attempt)))
	c.routed(res)
	if err == nil {
		c.smartServed(res)
	}
	if err != nil {
		if _, ok := routeError(err, req.Model); ok {
			c.routeFailed(err, key.OrgID, req.Model)
			return
		}
		c.fail(err)
		return
	}
	if req.Stream {
		c.stream(res, plan, stream, req, promptBytes)
		return
	}
	res.Cancel() // a non-stream response is complete; release the attempt now
	c.nonStream(res.Leaf, resp, req, promptBytes)
}

// bindLeaf records the leaf being tried: its price and names replace the
// previous attempt's, so the event, the cost and the log describe the leaf that
// served (or the last one tried).
func (c *call) bindLeaf(l *router.Leaf) {
	c.contacted = true
	c.ticket.Served(l.Provider.ID)
	c.ev.ProviderSlug, c.ev.Model = l.Provider.Slug, l.Model.Name
	c.providerType, c.upstreamID = l.Provider.Type, l.Model.UpstreamID
	c.rates, _ = c.h.pricing.Resolve(l.Provider.Type, l.Model.UpstreamID, l.Model.Pricing)
	c.priced = c.rates.PricedFor(c.unit)
	c.ri.provider, c.ri.model = l.Provider.Slug, l.Model.Name
}

// routeFailed rejects a request the router could not route.
func (c *call) routeFailed(err error, orgID, requested string) {
	e, ok := routeError(err, requested)
	if !ok {
		e = apiError{Status: http.StatusInternalServerError, Type: typeAPI, Code: "routing_error", Message: "The request could not be routed."}
	}
	if errors.Is(err, router.ErrInvalidConfig) {
		// Log the error (it names the config id), never the body.
		c.h.log.Error("routing config invalid", "trace_id", c.ev.TraceID, "org_id", orgID, "error", err.Error())
	}
	c.reject(e)
}

// policyError maps a CheckRequested failure to its 403.
func policyError(err error, name string) apiError {
	e := apiError{Status: http.StatusForbidden, Type: typePermission}
	if errors.Is(err, policy.ErrModelDenied) {
		e.Code = "model_denied"
		e.Message = fmt.Sprintf("The model '%s' is blocked by policy.", clip(name, 100))
		return e
	}
	e.Code = "model_not_allowed"
	e.Message = fmt.Sprintf("The model '%s' is not allowed for this API key.", clip(name, 100))
	return e
}

// readBody reads a request body under the size limit.
func readBody(body io.Reader) ([]byte, *apiError) {
	raw, err := io.ReadAll(body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, &apiError{Status: http.StatusRequestEntityTooLarge, Type: typeInvalidRequest, Code: "request_too_large", Message: "The request body is too large."}
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, &apiError{Status: http.StatusRequestTimeout, Type: typeInvalidRequest, Code: "request_timeout", Message: "The request body was not received in time.", Header: map[string]string{"Connection": "close"}}
		}
		e := errInvalidRequest("The request body could not be read.")
		return nil, &e
	}
	return raw, nil
}

// decodeChat validates the request body. Error messages never echo
// body content.
func decodeChat(raw []byte) (*canonical.ChatRequest, *apiError) {
	var req canonical.ChatRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		msg := "The request body is not valid JSON."
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) && ute.Field != "" {
			msg = fmt.Sprintf("Invalid value for field '%s'.", clip(ute.Field, 64))
		}
		e := errInvalidRequest(msg)
		return nil, &e
	}
	var bad string
	switch {
	case req.Model == "":
		bad = "'model' is required."
	case len(req.Messages) == 0:
		bad = "'messages' must be a non-empty array."
	default:
		bad = chatLimitProblem(&req)
	}
	if bad != "" {
		e := errInvalidRequest(bad)
		return nil, &e
	}
	return &req, nil
}

// chatLimitProblem checks n and every output limit the request carries, not
// only the one OutputLimit picks. It returns "" when all are in range.
func chatLimitProblem(req *canonical.ChatRequest) string {
	if req.N != nil && (*req.N < 1 || *req.N > policy.MaxChoices) {
		return fmt.Sprintf("'n' must be between 1 and %d.", policy.MaxChoices)
	}
	if bad := outputLimitProblem("max_tokens", req.MaxTokens); bad != "" {
		return bad
	}
	return outputLimitProblem("max_completion_tokens", req.MaxCompletionTokens)
}

// outputLimitProblem checks one output limit field; nil is unset.
func outputLimitProblem(field string, v *int) string {
	if v != nil && (*v < 1 || *v > policy.MaxOutputTokens) {
		return fmt.Sprintf("'%s' must be between 1 and %d.", field, policy.MaxOutputTokens)
	}
	return ""
}

// parseMetadata parses the x-gw-metadata header: a JSON object of string
// values with bounded size. An absent header gives nil.
func parseMetadata(v string) (map[string]string, error) {
	if strings.TrimSpace(v) == "" {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(v), &m); err != nil || m == nil {
		return nil, errors.New("x-gw-metadata must be a JSON object of string values")
	}
	if err := checkMetadataLimits(m); err != nil {
		return nil, err
	}
	return m, nil
}

// checkMetadataLimits applies the x-gw-metadata size limits.
func checkMetadataLimits(m map[string]string) error {
	if len(m) > maxMetadataKeys {
		return fmt.Errorf("x-gw-metadata allows at most %d keys", maxMetadataKeys)
	}
	for k, val := range m {
		if len(k) > maxMetadataKeyLen || len(val) > maxMetadataValueLen {
			return fmt.Errorf("x-gw-metadata keys are limited to %d bytes and values to %d bytes", maxMetadataKeyLen, maxMetadataValueLen)
		}
	}
	return nil
}

// clip truncates s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// fail handles an upstream error before the first response byte. The router
// turns its own deadlines into an error that wraps context.DeadlineExceeded, so
// the 504 follows from the error alone.
func (c *call) fail(err error) {
	if c.r.Context().Err() != nil {
		c.ev.Outcome = telemetry.OutcomeClientClosed
		return
	}
	timedOut := errors.Is(err, context.DeadlineExceeded)
	ae := upstreamError(err, timedOut)
	c.ev.ErrorKind = errorKind(err)
	if timedOut {
		c.ev.ErrorKind = ae.Code
	}
	var pe *policy.ProviderLimitError
	if errors.As(err, &pe) {
		c.ev.ErrorKind = ae.Code
	}
	writeErrorFor(c.w, c.ev.Surface, ae)
}

func (c *call) nonStream(l *router.Leaf, resp *canonical.ChatResponse, req *canonical.ChatRequest, promptBytes int) {
	resp.Model = req.Model // the caller's slug, not the upstream id
	if resp.Object == "" {
		resp.Object = "chat.completion"
	}
	if resp.ID == "" {
		resp.ID = "chatcmpl-" + c.ev.TraceID
	}
	if resp.Created == 0 {
		resp.Created = c.start.Unix()
	}
	tally := usageTally{reported: resp.Usage, outBytes: responseOutBytes(resp)}
	u, src := tally.resolve(promptBytes)
	body, err := encodeChatResponse(resp, u)
	if err != nil {
		c.reject(apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an unreadable response."})
		return
	}
	// Usage is settled before the headers go out so x-gw-cost can carry the
	// cost. Streams cannot do this: their headers precede the body.
	c.setUsage(u, src)
	c.storeReply(l, body)
	body, ok := c.guardOutput(body)
	if !ok {
		return
	}
	h := c.w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(headerProvider, l.Provider.Slug)
	if c.ev.Priced {
		h.Set(headerCost, pricing.FormatUSD(c.ev.CostNanoUSD))
	}
	c.w.WriteHeader(http.StatusOK)
	if _, err := c.w.Write(body); err != nil {
		c.ev.Outcome = telemetry.OutcomeClientClosed
	} else {
		c.ev.Outcome = telemetry.OutcomeOK
	}
}

// setUsage records final usage and, when the model is priced, its cost. An
// unpriced model records cost 0 with Priced false and warns once per model.
func (c *call) setUsage(u canonical.Usage, src telemetry.UsageSource) {
	c.ev.Usage, c.ev.UsageSource = u, src
	if src == telemetry.UsageNone {
		return
	}
	if c.priced {
		c.ev.CostNanoUSD, c.ev.Priced = c.rates.Cost(u), true
	} else {
		c.h.noteUnpriced(c.providerType, c.upstreamID)
	}
	// Settle the admission reservation with what was actually used. Every exit
	// that reaches here (success, stream end, client disconnect, stream error,
	// encode error) passes the tokens counted so far (D3). It is idempotent.
	tokens := u.TotalTokens
	if tokens == 0 {
		tokens = u.PromptTokens + u.CompletionTokens
	}
	c.ticket.Settle(tokens, c.ev.CostNanoUSD)
	c.providerHold.Settle(tokens, c.ev.CostNanoUSD)
}

// noteUnpriced logs one warning per (provider type, upstream id) for the life
// of the process. It logs ids only, never credentials or bodies.
func (h *chatHandler) noteUnpriced(providerType, model string) {
	if _, seen := h.unpriced.LoadOrStore(providerType+"\x00"+model, struct{}{}); seen {
		return
	}
	h.log.Warn("model has no price; cost recorded as 0", "provider_type", providerType, "model", model)
}

// stream relays an open stream. The router has already done everything that may
// be retried: the open phase (the adapter read the first frame) is over, so
// from here there is no retry and no fallback. res.Ctx stays live until the
// deferred res.Cancel.
func (c *call) stream(res *router.Result, plan *router.Plan, st canonical.Stream, req *canonical.ChatRequest, promptBytes int) {
	ctx := res.Ctx
	defer res.Cancel()
	defer func() { _ = st.Close() }()

	// The idle watchdog cancels the stream when no event arrives for the plan's
	// idle timeout. It is off unless the config sets stream_idle_timeout_ms.
	var idleFired atomic.Bool
	idleD := plan.IdleTimeout()
	var idle *time.Timer
	if idleD > 0 {
		idle = time.AfterFunc(idleD, func() { idleFired.Store(true); res.Cancel() })
		defer idle.Stop()
	}

	hdr := c.w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Accel-Buffering", "no")
	hdr.Set(headerProvider, res.Leaf.Provider.Slug)
	c.w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(c.w)
	enc := newChunkEncoder("chatcmpl-"+c.ev.TraceID, req.Model, c.start.Unix())
	var tally usageTally
	wantUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
	wroteFirst := false

	// write sends bytes and flushes them. A write error means the client is
	// gone.
	write := func(b []byte) bool {
		if len(b) == 0 {
			return true
		}
		if _, err := c.w.Write(b); err != nil {
			return false
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if !wroteFirst {
			wroteFirst = true
			c.ev.TTFB = c.h.now().Sub(c.start)
		}
		return true
	}
	frame := func(payload []byte) []byte {
		return append(append([]byte("data: "), payload...), '\n', '\n')
	}
	var stopIdle func()
	if len(c.outputChecks()) > 0 { // a request without checks builds nothing
		stopIdle = func() {
			if idle != nil {
				idle.Stop()
			}
		}
	}
	watch, endWatch := c.watchStream(stopIdle)
	defer endWatch()
	guard := c.guard.NewStream(c.ev.Surface, "chatcmpl-"+c.ev.TraceID, req.Model, watch)
	defer c.noteStream(guard) // bound now: guard is cleared once it has closed
	// send writes one SSE frame, through the guardrails when there are any.
	send := func(payload []byte) bool {
		if guard == nil {
			return write(frame(payload))
		}
		return write(guard.Write(frame(payload)))
	}
	// fail sends what is held, then an error frame.
	fail := func(payload []byte) {
		if guard != nil {
			write(guard.Close())
			if guard.Terminated() {
				return
			}
		}
		write(frame(payload))
	}
	settle := func() {
		c.setUsage(tally.resolve(promptBytes))
	}
	closed := func() {
		c.ev.Outcome = telemetry.OutcomeClientClosed
		settle()
	}

	for {
		if idle != nil {
			idle.Reset(idleD)
		}
		ev, err := st.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if c.r.Context().Err() != nil {
				closed()
				return
			}
			// After the first byte there is no retry and no fallback: one
			// SSE error frame, then the stream ends without [DONE].
			ae := upstreamError(err, false)
			c.ev.ErrorKind = errorKind(err)
			if idleFired.Load() {
				ae = upstreamError(context.DeadlineExceeded, true)
				c.ev.ErrorKind = ae.Code
			}
			c.ev.Outcome = telemetry.OutcomeStreamError
			settle()
			fail(ae.body())
			return
		}
		tally.observe(ev)
		payload, err := enc.Encode(ev)
		if err != nil {
			c.ev.Outcome = telemetry.OutcomeStreamError
			c.ev.ErrorKind = "encode_error"
			settle()
			return
		}
		if payload != nil && !send(payload) {
			closed()
			return
		}
		if guard != nil && guard.Terminated() {
			break
		}
	}

	settle()
	if guard != nil {
		// Release what is held: the usage chunk and [DONE] come after it.
		if !write(guard.Close()) {
			closed()
			return
		}
		guard, send = nil, func(payload []byte) bool { return write(frame(payload)) }
	}
	if wantUsage {
		// The usage chunk is always last, right before [DONE].
		payload, err := enc.UsageChunk(c.ev.Usage)
		if err == nil && !send(payload) {
			closed()
			return
		}
	}
	if !send([]byte("[DONE]")) {
		closed()
		return
	}
	c.ev.Outcome = telemetry.OutcomeOK
}
