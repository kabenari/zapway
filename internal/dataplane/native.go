package dataplane

// The pipeline of the non-canonical ingress surfaces (/v1/messages and
// /v1/responses). A target that speaks the surface gets the client body
// forwarded (D1); any other target needs a surfaceTranslator, and is skipped
// when there is none or the request cannot be translated without loss.
// Authentication, policy, routing, admission and usage are the chat path's.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/credpool"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// surfaceIngress describes one non-canonical ingress.
type surfaceIngress struct {
	surface canonical.Surface
	// translator serves targets that do not speak surface. nil: they are
	// skipped as incompatible_surface.
	translator surfaceTranslator
}

// surfaceTranslator converts between an ingress surface and the canonical
// format. It is used only for requests TranslationUnsafe calls safe.
type surfaceTranslator interface {
	// Request decodes the raw client body. Errors must not quote it.
	Request(body []byte) (*canonical.ChatRequest, error)
	// Response encodes a non-streaming reply. model is the name the client
	// asked for, id a fallback response id.
	Response(model, id string, resp *canonical.ChatResponse, usage canonical.Usage) ([]byte, error)
	// Stream returns the encoder of one streamed reply.
	Stream(model, id string) surfaceStream
}

// surfaceStream encodes canonical events as complete SSE frames.
type surfaceStream interface {
	// Event returns the frames for ev; empty when there is nothing to send.
	Event(ev canonical.Event) ([]byte, error)
	// End returns the closing frames.
	End(usage canonical.Usage) ([]byte, error)
}

// surfaceRequest is what the gateway itself reads from a native-surface body.
// Keys are matched exactly, as the upstream matches them.
type surfaceRequest struct {
	body     []byte
	model    string
	stream   bool
	limitKey string // the body field that bounds output
	limit    *int   // its value, or nil
	// Responses only (D2).
	store    *bool
	previous string // previous_response_id
}

func parseSurfaceRequest(s canonical.Surface, body []byte) (*surfaceRequest, *apiError) {
	bad := func(msg string) (*surfaceRequest, *apiError) {
		e := errInvalidRequest(msg)
		return nil, &e
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return bad("The request body is not a JSON object.")
	}
	req := &surfaceRequest{body: body, limitKey: "max_tokens"}
	if s == canonical.SurfaceResponses {
		req.limitKey = "max_output_tokens"
	}
	var background bool
	for _, f := range []struct {
		key string
		dst any
	}{{"model", &req.model}, {"stream", &req.stream}, {req.limitKey, &req.limit}, {"background", &background},
		{"store", &req.store}, {"previous_response_id", &req.previous}} {
		if s != canonical.SurfaceResponses && (f.key == "store" || f.key == "previous_response_id") {
			continue
		}
		if raw, ok := fields[f.key]; ok {
			if err := json.Unmarshal(raw, f.dst); err != nil {
				return bad("Invalid value for field '" + f.key + "'.")
			}
		}
	}
	if req.model == "" {
		return bad("'model' is required.")
	}
	// Every output limit field is checked, not only this surface's: a provider
	// may honour another one that was forwarded untouched.
	for _, key := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var v *int
		if err := json.Unmarshal(raw, &v); err != nil {
			return bad("Invalid value for field '" + key + "'.")
		}
		if msg := outputLimitProblem(key, v); msg != "" {
			return bad(msg)
		}
	}
	if background {
		// Its usage arrives after the request ends, so it could not be charged.
		return bad("'background' is not supported.")
	}
	return req, nil
}

// setField returns body with one top-level field set.
func setField(body []byte, key string, v any) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	n, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	fields[key] = n
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fields); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}

// nativeCall is a target's native entry points for one surface.
type nativeCall struct {
	unary  func(context.Context, *provider.NativeRequest) (*provider.NativeResponse, error)
	stream func(context.Context, *provider.NativeRequest) (provider.NativeStream, error)
}

// native returns how tg serves surface s for model without translation.
func (tg *target) native(s canonical.Surface, model string) (nativeCall, bool) {
	if tg.nativeModel != nil && !tg.nativeModel.SupportsNativeModel(model) {
		return nativeCall{}, false
	}
	switch {
	case s == canonical.SurfaceMessages && tg.messages != nil:
		return nativeCall{tg.messages.Messages, tg.messages.MessagesStream}, true
	case s == canonical.SurfaceResponses && tg.responses != nil:
		return nativeCall{tg.responses.Responses, tg.responses.ResponsesStream}, true
	}
	return nativeCall{}, false
}

// forwardedHeader is the client header an adapter may pick from: never the
// client's credentials or gateway headers.
func forwardedHeader(h http.Header) http.Header {
	out := h.Clone()
	for _, k := range []string{"Authorization", "X-Api-Key", "Api-Key", "Cookie", "Proxy-Authorization"} {
		out.Del(k)
	}
	for k := range out {
		if strings.HasPrefix(k, "X-Gw-") {
			delete(out, k)
		}
	}
	return out
}

// serveSurface returns the handler of one non-canonical ingress.
func (h *chatHandler) serveSurface(in surfaceIngress) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := &call{h: h, w: asStatusWriter(w), r: r, ri: reqInfoFrom(r.Context()), start: h.now()}
		c.ev = telemetry.Event{
			TraceID:     traceIDFrom(r.Context()),
			Time:        c.start.UTC(),
			Surface:     in.surface,
			Outcome:     telemetry.OutcomeError,
			UsageSource: telemetry.UsageNone,
		}
		defer c.finish()
		c.runSurface(in)
	}
}

func (c *call) runSurface(in surfaceIngress) {
	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}
	body, apiErr := readBody(c.r.Body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	body, ok = c.guardInput(eff, body)
	if !ok {
		return
	}
	if in.surface != canonical.SurfaceEmbeddings {
		c.pickForLabel(snap, key, eff, body)
	}
	req, apiErr := parseSurfaceRequest(in.surface, body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	c.ev.Stream, c.ri.stream = req.stream, req.stream
	tags, ok := c.metadataAndModel(eff, req.model)
	if !ok {
		return
	}
	c.executeSurface(in, snap, key, eff, req, tags)
}

// executeSurface routes, admits and runs one native-surface request. It is
// execute for a request that may be forwarded untranslated.
func (c *call) executeSurface(in surfaceIngress, snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, req *surfaceRequest, tags map[string]string) {
	// Both reads fail closed: an unreadable body is rejected, not forwarded.
	unsafe, err := canonical.TranslationUnsafe(in.surface, req.body)
	if err != nil {
		c.reject(errInvalidRequest("The request body has an unsupported shape."))
		return
	}
	view, err := canonical.ViewFromBody(in.surface, req.body)
	if err != nil {
		c.reject(errInvalidRequest("The request body has an unsupported shape."))
		return
	}
	promptBytes := len(view.Text())
	messages := in.surface == canonical.SurfaceMessages
	responses := in.surface == canonical.SurfaceResponses
	promptBytes += toolBytes(req.body)
	// prev is where the response being continued lives; nil for a new one.
	var prev *affinity.Entry
	if responses {
		if e := checkResponses(eff, req.body); e != nil {
			c.reject(*e)
			return
		}
		if req.previous != "" {
			var found bool
			if prev, found = c.previous(key, req.previous); !found {
				c.reject(errPreviousNotFound)
				return
			}
			// The provider bills the history too (D3).
			promptBytes += int(prev.Tokens) * 7 / 2
		}
	}
	if messages {
		typ, err := deniedTool(eff, req.body)
		if err != nil {
			c.reject(errInvalidRequest("The request body has an unsupported shape."))
			return
		}
		if typ != "" {
			c.reject(toolError(typ))
			return
		}
	}

	// chat is the translated request; nil means translated targets are skipped.
	var chat *canonical.ChatRequest
	var translateErr error
	if in.translator != nil && unsafe == canonical.UnsafeNone {
		if chat, translateErr = in.translator.Request(req.body); translateErr != nil {
			chat = nil
		} else {
			chat.Stream = req.stream
		}
	}

	capable := c.h.checkLeaf(snap, provider.CapChat, req.stream)
	check := func(l *router.Leaf) router.Reason {
		if r := capable(l); r != router.ReasonNone {
			return r
		}
		if _, ok := c.h.targets.get(snap, l.Provider).native(in.surface, l.Model.UpstreamID); !ok && chat == nil {
			c.h.log.Debug("target skipped", "trace_id", c.ev.TraceID, "slug", l.Slug,
				"reason", string(router.ReasonIncompatibleSurface), "unsafe", string(unsafe))
			return router.ReasonIncompatibleSurface
		}
		return router.ReasonNone
	}
	fail := func(err error) {
		if e, ok := routeError(err, req.model); ok && e.Code == string(router.ReasonIncompatibleSurface) && translateErr != nil {
			c.reject(errInvalidRequest("The request body could not be translated for any target."))
			return
		}
		if e, ok := routeError(err, req.model); ok && prev != nil && pinnedError(e).Code == errAffinityUnavailable.Code {
			c.reject(errAffinityUnavailable)
			return
		}
		c.routeFailed(err, key.OrgID, req.model)
	}
	input := c.routeInput(snap, key, eff, tags, req.stream, check)
	smart := c.smartRoute(snap, key, req.model, input)
	if smart != nil {
		// Every target at first: admission is priced at the dearest.
		input.Smart = smart.AllTargets()
	}
	if prev != nil {
		input.Saver = nil // the response to continue lives on one of the targets
		smart = nil       // and stays there: no label is asked for
	}
	plan, err := c.h.router.Resolve(snap, key, req.model, input)
	if err != nil {
		fail(err)
		return
	}
	if prev != nil {
		var ok bool
		if plan, ok = pinPlan(plan, prev); !ok {
			c.reject(errAffinityUnavailable)
			return
		}
	}

	rates, providers, maxOutput := c.h.planPricing(plan)
	tk, err := c.h.adm.Admit(policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff,
		Rates: rates, Providers: providers,
		InputTokens: estimateTokens(promptBytes), ModelMaxOutput: maxOutput,
		BudgetOnly:      c.budgetOnly(),
		RequestedOutput: derefInt(req.limit),
	})
	if err != nil {
		c.reject(quotaError(c.ev.Surface, err))
		return
	}
	if c.hold(tk) {
		return
	}
	c.ticket = tk
	if spent := tk.SpentProviders(); len(spent) > 0 {
		input.Check = withoutProviders(check, spent)
		if plan, err = c.h.router.Resolve(snap, key, req.model, input); err != nil {
			fail(err)
			return
		}
		if prev != nil {
			var ok bool
			if plan, ok = pinPlan(plan, prev); !ok {
				c.reject(errAffinityUnavailable)
				return
			}
		}
	}
	body, err := c.filterBody(eff, in.surface, req.body)
	if err != nil {
		c.reject(errInvalidRequest("The request body has an unsupported shape."))
		return
	}
	if chat != nil {
		chat = c.filterChat(eff, chat)
	}
	if eff.ZeroRetention() && in.surface == canonical.SurfaceResponses {
		// The provider must not keep the conversation either.
		if body, err = setField(body, "store", false); err != nil {
			c.reject(errInvalidRequest("The request body has an unsupported shape."))
			return
		}
	}
	if n := tk.ClampedOutput(); n > 0 {
		c.clamp = n
		if body, err = setField(body, req.limitKey, n); err != nil {
			c.reject(errInvalidRequest("The request body has an unsupported shape."))
			return
		}
		c.w.Header().Add(headerWarning, "max_tokens_clamped")
	}
	header := forwardedHeader(c.r.Header)
	if messages {
		if body, err = c.restrictBetas(eff, header, body); err == nil && c.clamp > 0 {
			body, err = clampThinking(body, c.clamp)
		}
		if err != nil {
			c.reject(errInvalidRequest("The request body has an unsupported shape."))
			return
		}
	}

	if smart != nil {
		if plan, err = c.routeSmart(snap, key, eff, req.model, input, plan, smart, smartRequest{surface: in.surface,
			body: req.body, promptBytes: promptBytes, tags: tags}); err != nil {
			fail(err)
			return
		}
	}
	if !req.stream && c.serveCachedSurface(snap, key, eff, plan, in.surface, body, header) {
		c.smartServed(nil)
		return
	}

	// Only the winning attempt's variables are read, chosen by native.
	var (
		native bool
		nResp  *provider.NativeResponse
		nSt    provider.NativeStream
		cResp  *canonical.ChatResponse
		cSt    canonical.Stream
	)
	var cred credpool.Choice
	if prev != nil {
		cred.Pin = prev.CredentialID
	}
	attempt := func(ctx context.Context, l *router.Leaf) error {
		c.bindLeaf(l)
		cred.ID = ""
		ctx = credpool.WithChoice(ctx, &cred)
		tg := c.h.targets.get(snap, l.Provider)
		var err error
		var call nativeCall
		if call, native = tg.native(in.surface, l.Model.UpstreamID); native {
			nr := &provider.NativeRequest{Body: body, Model: l.Model.UpstreamID, Header: header}
			if req.stream {
				nSt, err = call.stream(ctx, nr)
			} else {
				nResp, err = call.unary(ctx, nr)
			}
			return err
		}
		up := *chat // the check guarantees a translated request here
		up.Model = l.Model.UpstreamID
		if c.clamp > 0 {
			applyClamp(&up, chat, c.clamp)
		}
		if req.stream {
			cSt, err = tg.p.ChatStream(ctx, &up)
		} else {
			cResp, err = tg.p.Chat(ctx, &up)
		}
		return err
	}
	c.jobTimeout(plan)
	res, err := c.h.router.Run(c.r.Context(), plan, c.watched(plan, c.limited(snap, &cred, attempt)))
	c.routed(res)
	if err == nil {
		c.smartServed(res)
	}
	if err != nil {
		if _, ok := routeError(err, req.model); ok {
			fail(err)
			return
		}
		if prev != nil && targetDown(err) && c.r.Context().Err() == nil {
			c.ev.ErrorKind = errAffinityUnavailable.Code
			writeErrorFor(c.w, c.ev.Surface, errAffinityUnavailable)
			return
		}
		c.fail(err)
		return
	}
	if responses {
		stores := req.store == nil || *req.store
		switch {
		case !stores:
		case !native:
			c.w.Header().Add(headerWarning, warnStoreIgnored)
		case !eff.ZeroRetention():
			c.stored = &affinity.Entry{
				ResponseRef: affinity.Ref{KeyID: key.ID}, OrgID: key.OrgID,
				ProviderID: res.Leaf.Provider.ID, CredentialID: cred.ID, Slug: res.Leaf.Slug,
			}
		}
	}
	switch {
	case native && req.stream:
		c.relayNative(res, plan, nSt, promptBytes)
	case req.stream:
		c.relayTranslated(res, plan, cSt, in.translator.Stream(req.model, c.fallbackID(in.surface)), promptBytes)
	case native:
		res.Cancel()
		c.nativeReply(res.Leaf, nResp, promptBytes)
	default:
		res.Cancel()
		tally := usageTally{reported: cResp.Usage, outBytes: responseOutBytes(cResp)}
		u, src := tally.resolve(promptBytes)
		out, err := in.translator.Response(req.model, c.fallbackID(in.surface), cResp, u)
		c.setUsage(u, src)
		if err != nil {
			c.reject(apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an unreadable response."})
			return
		}
		c.writeReply(res.Leaf, http.StatusOK, out)
	}
}

func (c *call) fallbackID(s canonical.Surface) string {
	if s == canonical.SurfaceMessages {
		return "msg_" + c.ev.TraceID
	}
	return "resp_" + c.ev.TraceID
}

// nativeReply relays a non-streaming passthrough reply unchanged.
func (c *call) nativeReply(l *router.Leaf, resp *provider.NativeResponse, promptBytes int) {
	var tally usageTally
	tally.reported = resp.Usage
	if view, err := canonical.ViewFromResponseBody(c.ev.Surface, resp.Body); err == nil {
		tally.outBytes = len(view.Text())
	} else {
		tally.outBytes = len(resp.Body)
	}
	c.setUsage(tally.resolve(promptBytes))
	c.writeReply(l, resp.Status, resp.Body)
}

// writeReply writes a JSON reply after usage is settled.
func (c *call) writeReply(l *router.Leaf, status int, body []byte) {
	if status == http.StatusOK {
		c.storeReply(l, body)
	}
	id := ""
	if c.stored != nil {
		id = responseID(body)
	}
	body, ok := c.guardOutput(body)
	if !ok {
		return
	}
	if c.verdict != "blocked" {
		// Recorded before the reply goes out, so a follow-up always finds it.
		c.remember(id, c.ev.Usage.TotalTokens)
	}
	h := c.w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(headerProvider, l.Provider.Slug)
	if c.ev.Priced {
		h.Set(headerCost, pricing.FormatUSD(c.ev.CostNanoUSD))
	}
	c.w.WriteHeader(status)
	if _, err := c.w.Write(body); err != nil {
		c.ev.Outcome = telemetry.OutcomeClientClosed
	} else {
		c.ev.Outcome = telemetry.OutcomeOK
	}
}

// startSSE writes the stream headers and returns the frame writer, which
// reports false when the client is gone.
func (c *call) startSSE(l *router.Leaf) func([]byte) bool {
	h := c.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	h.Set(headerProvider, l.Provider.Slug)
	c.w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(c.w)
	wrote := false
	return func(b []byte) bool {
		if len(b) == 0 {
			return true
		}
		if _, err := c.w.Write(b); err != nil {
			return false
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if !wrote {
			wrote = true
			c.ev.TTFB = c.h.now().Sub(c.start)
		}
		return true
	}
}

// idleWatch cancels the attempt when reset is not called within the plan's
// idle timeout.
func idleWatch(d time.Duration, cancel context.CancelFunc) (reset, stop func(), fired *atomic.Bool) {
	fired = &atomic.Bool{}
	if d <= 0 {
		return func() {}, func() {}, fired
	}
	t := time.AfterFunc(d, func() { fired.Store(true); cancel() })
	return func() { t.Reset(d) }, func() { t.Stop() }, fired
}

// streamFailure records a mid-stream error and returns the client's frame.
func (c *call) streamFailure(err error, idle bool) []byte {
	ae := upstreamError(err, false)
	c.ev.ErrorKind = errorKind(err)
	if idle {
		ae = upstreamError(context.DeadlineExceeded, true)
		c.ev.ErrorKind = ae.Code
	}
	c.ev.Outcome = telemetry.OutcomeStreamError
	return errorFrame(c.ev.Surface, ae)
}

// errorFrame is the SSE error event of surface.
func errorFrame(s canonical.Surface, e apiError) []byte {
	data := e.bodyFor(s)
	if s == canonical.SurfaceResponses {
		data, _ = json.Marshal(map[string]string{"type": "error", "code": e.Code, "message": e.Message}) // strings always marshal
	}
	return append(append([]byte("event: error\ndata: "), data...), '\n', '\n')
}

// relayNative copies a passthrough stream to the client, watching it only for
// usage and for how it ends. There is no retry from here.
func (c *call) relayNative(res *router.Result, plan *router.Plan, st provider.NativeStream, promptBytes int) {
	defer res.Cancel()
	defer func() { _ = st.Close() }()
	reset, stop, fired := idleWatch(plan.IdleTimeout(), res.Cancel)
	defer stop()
	send := c.startSSE(res.Leaf)
	watch, endWatch := c.watchStream(stop)
	defer endWatch()
	guard := c.guard.NewStream(c.ev.Surface, c.fallbackID(c.ev.Surface), c.ri.model, watch)
	defer c.noteStream(guard)

	tap := sseTap{surface: c.ev.Surface}
	// settle charges what the adapter reported. A stream that did not finish
	// reports less than was generated, so the relayed text is a floor.
	settle := func() {
		est := estimateUsage(promptBytes, tap.outBytes)
		u := st.Usage()
		if u == nil {
			c.setUsage(est, telemetry.UsageEstimated)
			return
		}
		src := telemetry.UsageProvider
		if !tap.done {
			if est.CompletionTokens > u.CompletionTokens {
				u.CompletionTokens, src = est.CompletionTokens, telemetry.UsageEstimated
			}
			if u.PromptTokens == 0 {
				u.PromptTokens, src = est.PromptTokens, telemetry.UsageEstimated
			}
			u.TotalTokens = u.PromptTokens + u.CompletionTokens
		}
		c.setUsage(*u, src)
	}
	closed := func() {
		c.ev.Outcome = telemetry.OutcomeClientClosed
		settle()
	}

	buf := make([]byte, 32<<10)
	var rerr error
	for rerr == nil {
		reset()
		var n int
		n, rerr = st.Read(buf)
		tap.write(buf[:n])
		out := buf[:n]
		if guard != nil {
			out = guard.Write(out)
		}
		// Recorded before the last event goes out, so a follow-up finds it.
		if tap.done && !tap.failed && (guard == nil || !guard.Terminated()) {
			est := estimateUsage(promptBytes, tap.outBytes)
			if u := st.Usage(); u != nil && u.TotalTokens > 0 {
				est = *u
			}
			c.remember(tap.id, est.TotalTokens)
		}
		if !send(out) {
			closed()
			return
		}
		if guard != nil && guard.Terminated() {
			// The filter has ended the reply; the upstream is not read further.
			c.forget(tap.id)
			settle()
			c.ev.Outcome = telemetry.OutcomeOK
			return
		}
	}
	if c.r.Context().Err() != nil {
		closed()
		return
	}
	settle()
	if guard != nil {
		last := guard.Close()
		if guard.Terminated() {
			c.forget(tap.id)
		}
		if !send(last) {
			c.ev.Outcome = telemetry.OutcomeClientClosed
			return
		}
		if guard.Terminated() {
			c.ev.Outcome = telemetry.OutcomeOK
			return
		}
	}
	switch {
	case tap.failed: // the upstream's own error event already reached the client
		c.ev.Outcome, c.ev.ErrorKind = telemetry.OutcomeStreamError, "upstream"
	case errors.Is(rerr, io.EOF) && tap.done:
		c.ev.Outcome = telemetry.OutcomeOK
	default:
		if errors.Is(rerr, io.EOF) {
			rerr = io.ErrUnexpectedEOF
		}
		frame := c.streamFailure(rerr, fired.Load())
		// A filtered stream only ever sent whole events.
		if guard == nil && !tap.atBoundary() {
			frame = append([]byte("\n\n"), frame...)
		}
		send(frame)
	}
}

// relayTranslated is the stream path of a translated target.
func (c *call) relayTranslated(res *router.Result, plan *router.Plan, st canonical.Stream, enc surfaceStream, promptBytes int) {
	ctx := res.Ctx
	defer res.Cancel()
	defer func() { _ = st.Close() }()
	reset, stop, fired := idleWatch(plan.IdleTimeout(), res.Cancel)
	defer stop()
	write := c.startSSE(res.Leaf)
	watch, endWatch := c.watchStream(stop)
	defer endWatch()
	guard := c.guard.NewStream(c.ev.Surface, c.fallbackID(c.ev.Surface), c.ri.model, watch)
	defer c.noteStream(guard)
	send := func(b []byte) bool {
		if guard != nil {
			b = guard.Write(b)
		}
		return write(b)
	}
	// finish sends what is held, then last, unless the filter ended the reply.
	finish := func(last []byte) bool {
		if guard != nil {
			if !write(guard.Close()) {
				return false
			}
			if guard.Terminated() {
				return true
			}
		}
		return write(last)
	}

	var tally usageTally
	settle := func() { c.setUsage(tally.resolve(promptBytes)) }
	closed := func() {
		c.ev.Outcome = telemetry.OutcomeClientClosed
		settle()
	}
	encodeFailed := func() {
		c.ev.Outcome, c.ev.ErrorKind = telemetry.OutcomeStreamError, "encode_error"
		settle()
	}
	for {
		reset()
		ev, err := st.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if c.r.Context().Err() != nil {
				closed()
				return
			}
			frame := c.streamFailure(err, fired.Load())
			settle()
			finish(frame)
			return
		}
		tally.observe(ev)
		out, err := enc.Event(ev)
		if err != nil {
			encodeFailed()
			return
		}
		if !send(out) {
			closed()
			return
		}
		if guard != nil && guard.Terminated() {
			settle()
			c.ev.Outcome = telemetry.OutcomeOK
			return
		}
	}
	settle()
	out, err := enc.End(c.ev.Usage)
	if err != nil {
		encodeFailed()
		return
	}
	// The closing frames go through the filter, which releases held text first.
	if !send(out) || !finish(nil) {
		closed()
		return
	}
	c.ev.Outcome = telemetry.OutcomeOK
}

// maxTapLine bounds the partial line the tap holds.
const maxTapLine = 16 << 20

// sseTap follows a native stream: how much text it carried and whether it
// ended properly. It never changes the bytes.
type sseTap struct {
	surface canonical.Surface

	line []byte
	skip bool // the current line exceeded maxTapLine
	last [2]byte

	outBytes     int
	done, failed bool
	id           string // Responses: the response id
}

// atBoundary reports whether the bytes so far end on a blank line.
func (t *sseTap) atBoundary() bool {
	return t.last == [2]byte{} || t.last == [2]byte{'\n', '\n'} || t.last == [2]byte{'\n', '\r'}
}

func (t *sseTap) write(b []byte) {
	switch {
	case len(b) > 1:
		t.last = [2]byte{b[len(b)-2], b[len(b)-1]}
	case len(b) == 1:
		t.last = [2]byte{t.last[1], b[0]}
	}
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		part := b
		if i >= 0 {
			part = b[:i]
		}
		if !t.skip {
			t.line = append(t.line, part...)
			if len(t.line) > maxTapLine {
				t.line, t.skip = nil, true
			}
		}
		if i < 0 {
			return
		}
		if !t.skip {
			t.read(bytes.TrimRight(t.line, "\r"))
		}
		t.line, t.skip = t.line[:0], false
		b = b[i+1:]
	}
}

// ended records a terminal event name.
func (t *sseTap) ended(name string) {
	switch {
	case name == "error" || name == "response.failed":
		t.failed = true
	case t.surface == canonical.SurfaceMessages && name == "message_stop",
		t.surface == canonical.SurfaceResponses && (name == "response.completed" || name == "response.incomplete"):
		t.done = true
	}
}

func (t *sseTap) read(line []byte) {
	// The event line classifies an event whose data is too large to hold.
	if name, ok := bytes.CutPrefix(line, []byte("event:")); ok {
		t.ended(string(bytes.TrimSpace(name)))
		return
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	var ev struct {
		Type     string          `json:"type"`
		Delta    json.RawMessage `json:"delta"`
		Response struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	t.ended(ev.Type)
	if t.id == "" {
		t.id = ev.Response.ID
	}
	switch {
	case ev.Type == "content_block_delta":
		var d struct {
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
			JSON     string `json:"partial_json"`
		}
		if json.Unmarshal(ev.Delta, &d) == nil {
			t.outBytes += len(d.Text) + len(d.Thinking) + len(d.JSON)
		}
	case strings.HasSuffix(ev.Type, ".delta"):
		var s string
		if json.Unmarshal(ev.Delta, &s) == nil {
			t.outBytes += len(s)
		}
	}
}
