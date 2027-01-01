package dataplane

// Audio (WI-58): POST /v1/audio/speech and /v1/audio/transcriptions. Audio is
// held in memory only while the request runs: it is never stored, logged or
// put on a usage event, so request logging is off on both surfaces.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	maxSpeechChars  = 4096 // OpenAI's limit on 'input' and 'instructions'
	maxFormParts    = 64
	maxFormValue    = 64 << 10
	audioChunk      = 32 << 10
	audioBytesPerMS = 2 // 16 kbit/s: the lowest rate assumed, so the longest audio
	audioTokensPerS = 100
)

// speechFormats are OpenAI's response formats and their content types.
var speechFormats = map[string]string{
	"mp3": "audio/mpeg", "opus": "audio/ogg", "aac": "audio/aac",
	"flac": "audio/flac", "wav": "audio/wav", "pcm": "audio/pcm",
}

// newCall starts the call state of a request on surface.
func (h *chatHandler) newCall(w http.ResponseWriter, r *http.Request, surface canonical.Surface) *call {
	c := &call{h: h, w: asStatusWriter(w), r: r, ri: reqInfoFrom(r.Context()), start: h.now()}
	c.ev = telemetry.Event{
		TraceID:     traceIDFrom(r.Context()),
		Time:        c.start.UTC(),
		Surface:     surface,
		Outcome:     telemetry.OutcomeError,
		UsageSource: telemetry.UsageNone,
	}
	return c
}

// noCapture turns request logging off: no body of this request may be stored.
func (c *call) noCapture() {
	c.capture = false
	c.w.tee = nil
}

// guardText applies the output rules to text that will leave the gateway, or be
// spoken. It returns the text to use, and writes the error itself when ok is
// false.
func (c *call) guardText(text string) (string, bool) {
	// Not a model's whole reply: rules that judge one do not apply.
	guard := c.guard.Fragments()
	if !guard.HasOutput() {
		if len(c.outputChecks()) > 0 {
			return c.checkText(text)
		}
		return text, true
	}
	type message struct {
		Content string `json:"content"`
	}
	type reply struct {
		Choices []struct {
			Message message `json:"message"`
		} `json:"choices"`
	}
	var in reply
	in.Choices = append(in.Choices, struct {
		Message message `json:"message"`
	}{message{text}})
	raw, err := json.Marshal(in)
	if err != nil {
		c.reject(errGuardOutput)
		return "", false
	}
	out, rep, err := guard.Output(canonical.SurfaceChatCompletions, raw)
	if err != nil {
		c.note("output", "blocked")
		c.reject(errGuardOutput)
		return "", false
	}
	c.noteReport("output", rep, "blocked")
	var got reply
	if rep.Has(guardrails.Block) {
		c.reject(errContentBlocked)
		return "", false
	}
	if json.Unmarshal(out, &got) != nil || len(got.Choices) != 1 {
		c.reject(errGuardOutput)
		return "", false
	}
	if len(c.outputChecks()) > 0 {
		return c.checkText(got.Choices[0].Message.Content)
	}
	return got.Choices[0].Message.Content, true
}

// routeFor resolves the plan for a request that needs one capability.
func (c *call) routeFor(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, tags map[string]string,
	model string, need provider.Capability, stream bool) (*router.Plan, router.Input, bool) {
	in := router.Input{Tags: tags, Stream: stream, Deny: eff, Check: c.h.checkLeaf(snap, need, false)}
	plan, err := c.h.router.Resolve(snap, key, model, in)
	if err != nil {
		c.routeFailed(err, key.OrgID, model)
		return nil, in, false
	}
	return plan, in, true
}

// admit runs admission for plan and, when a provider's budget is used up,
// routes again without it.
func (c *call) admit(snap *snapshot.Snapshot, key *snapshot.Key, model string, plan *router.Plan, in router.Input, req policy.AdmitRequest) (*router.Plan, bool) {
	tk, err := c.h.adm.Admit(req)
	if err != nil {
		c.reject(quotaError(c.ev.Surface, err))
		return nil, false
	}
	c.ticket = tk
	if spent := tk.SpentProviders(); len(spent) > 0 {
		in.Check = withoutProviders(in.Check, spent)
		if plan, err = c.h.router.Resolve(snap, key, model, in); err != nil {
			c.routeFailed(err, key.OrgID, model)
			return nil, false
		}
	}
	return plan, true
}

// runPlan executes plan and writes the error itself when ok is false.
func (c *call) runPlan(key *snapshot.Key, model string, plan *router.Plan, attempt router.AttemptFunc) (*router.Result, bool) {
	res, err := c.h.router.Run(c.r.Context(), plan, attempt)
	c.ev.Attempts, c.ev.Fallbacks = res.Attempts, res.Fallbacks
	c.ri.attempts, c.ri.fallbacks = res.Attempts, res.Fallbacks
	if err != nil {
		if _, ok := routeError(err, model); ok {
			c.routeFailed(err, key.OrgID, model)
		} else {
			c.fail(err)
		}
		return nil, false
	}
	return res, true
}

// sendReply sends a complete reply and records the outcome.
func (c *call) sendReply(l *router.Leaf, contentType string, body []byte) {
	h := c.w.Header()
	h.Set("Content-Type", contentType)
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

// speechRequest is the accepted body of POST /v1/audio/speech.
type speechRequest struct {
	canonical.SpeechRequest
	StreamFormat string `json:"stream_format"`
}

func decodeSpeech(raw []byte) (*speechRequest, *apiError) {
	var req speechRequest
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		e := errInvalidRequest("The request body is not a valid speech request: check the field names and types.")
		return nil, &e
	}
	var bad string
	_, knownFormat := speechFormats[req.Format]
	switch {
	case req.Model == "":
		bad = "'model' is required."
	case req.Input == "":
		bad = "'input' is required."
	case utf8.RuneCountInString(req.Input) > maxSpeechChars:
		bad = "'input' is limited to 4096 characters."
	case utf8.RuneCountInString(req.Instructions) > maxSpeechChars:
		bad = "'instructions' is limited to 4096 characters."
	case req.Format != "" && !knownFormat:
		bad = "'response_format' must be mp3, opus, aac, flac, wav or pcm."
	case req.Speed != nil && (*req.Speed < 0.25 || *req.Speed > 4):
		bad = "'speed' must be between 0.25 and 4."
	case req.StreamFormat != "" && req.StreamFormat != "audio" && req.StreamFormat != "sse":
		bad = "'stream_format' must be 'audio' or 'sse'."
	}
	if bad != "" {
		e := errInvalidRequest(bad)
		return nil, &e
	}
	return &req, nil
}

// serveSpeech handles POST /v1/audio/speech. The audio is relayed as it
// arrives; there is no retry or fallback after its first byte.
func (h *chatHandler) serveSpeech(w http.ResponseWriter, r *http.Request) {
	c := h.newCall(w, r, canonical.SurfaceSpeech)
	c.unit = pricing.UnitSpeech
	defer c.finish()

	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}
	c.noCapture()
	raw, apiErr := readBody(c.r.Body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	if raw, ok = c.guardInput(eff, raw); !ok {
		return
	}
	req, apiErr := decodeSpeech(raw)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	tags, ok := c.metadataAndModel(eff, req.Model)
	if !ok {
		return
	}
	// The audio says what the text says and cannot be checked afterwards, so
	// the output rules apply to the text before it is spoken.
	if req.Input, ok = c.guardText(req.Input); !ok {
		return
	}
	c.ev.Stream, c.ri.stream = true, true

	plan, in, ok := c.routeFor(snap, key, eff, tags, req.Model, provider.CapSpeech, true)
	if !ok {
		return
	}
	chars := utf8.RuneCountInString(req.Input)
	tokens := estimateTokens(len(req.Input))
	rates, providers, _ := h.planPricing(plan)
	plan, ok = c.admit(snap, key, req.Model, plan, in, policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff, Rates: rates, Providers: providers,
		NoOutput: true, Unit: c.unit, InputTokens: tokens, Characters: chars,
	})
	if !ok {
		return
	}

	var (
		resp  *canonical.SpeechResponse
		first []byte
	)
	res, ok := c.runPlan(key, req.Model, plan, c.limited(snap, nil, func(ctx context.Context, l *router.Leaf) error {
		c.bindLeaf(l)
		up := req.SpeechRequest
		up.Model = l.Model.UpstreamID
		r, err := h.targets.get(snap, l.Provider).speaker.Speech(ctx, &up)
		if err != nil {
			return err
		}
		// The attempt is over only when audio arrives, so a reply that dies
		// before it can still fall back.
		buf := make([]byte, audioChunk)
		n, err := io.ReadAtLeast(r.Audio, buf, 1)
		if err != nil {
			_ = r.Audio.Close()
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			return gwerr.Wrap(gwerr.KindRetryable, errors.New("the provider sent no audio"))
		}
		resp, first = r, buf[:n]
		return nil
	}))
	if !ok {
		return
	}
	defer res.Cancel()
	defer func() { _ = resp.Audio.Close() }()

	// The provider accepted the text, so it is charged whatever happens next.
	c.setUsage(canonical.Usage{PromptTokens: tokens, TotalTokens: tokens, Characters: chars}, telemetry.UsageEstimated)
	c.relayAudio(res, plan, req, resp, first)
}

// relayAudio copies the audio to the client, as raw bytes or as OpenAI's
// server-sent events.
func (c *call) relayAudio(res *router.Result, plan *router.Plan, req *speechRequest, resp *canonical.SpeechResponse, first []byte) {
	sse := req.StreamFormat == "sse"
	hdr := c.w.Header()
	format := req.Format
	if format == "" {
		format = "mp3"
	}
	if sse {
		hdr.Set("Content-Type", "text/event-stream")
	} else {
		hdr.Set("Content-Type", speechFormats[format])
	}
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Accel-Buffering", "no")
	hdr.Set(headerProvider, res.Leaf.Provider.Slug)
	if c.ev.Priced {
		hdr.Set(headerCost, pricing.FormatUSD(c.ev.CostNanoUSD))
	}
	if resp.Warning != "" {
		hdr.Add(headerWarning, resp.Warning)
	}
	c.w.WriteHeader(http.StatusOK)

	var idleFired atomic.Bool
	idleD := plan.IdleTimeout()
	var idle *time.Timer
	if idleD > 0 {
		idle = time.AfterFunc(idleD, func() { idleFired.Store(true); res.Cancel() })
		defer idle.Stop()
	}
	rc := http.NewResponseController(c.w)
	write := func(b []byte) bool {
		if _, err := c.w.Write(b); err != nil {
			return false
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if c.ev.TTFB == 0 {
			c.ev.TTFB = c.h.now().Sub(c.start)
		}
		return true
	}
	event := func(v any) bool {
		b, err := json.Marshal(v)
		return err == nil && write(append(append([]byte("data: "), b...), '\n', '\n'))
	}
	send := func(b []byte) bool {
		if !sse {
			return write(b)
		}
		return event(map[string]string{"type": "speech.audio.delta", "audio": base64.StdEncoding.EncodeToString(b)})
	}
	if !send(first) {
		c.ev.Outcome = telemetry.OutcomeClientClosed
		return
	}
	buf := make([]byte, audioChunk)
	for {
		if idle != nil {
			idle.Reset(idleD)
		}
		n, err := resp.Audio.Read(buf)
		if n > 0 && !send(buf[:n]) {
			c.ev.Outcome = telemetry.OutcomeClientClosed
			return
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if c.r.Context().Err() != nil {
				c.ev.Outcome = telemetry.OutcomeClientClosed
				return
			}
			ae := upstreamError(gwerr.FromTransport(err), idleFired.Load())
			c.ev.Outcome, c.ev.ErrorKind = telemetry.OutcomeStreamError, ae.Code
			if sse {
				write(append(append([]byte("data: "), ae.body()...), '\n', '\n'))
				return
			}
			// Cut the connection, so a partial file is not taken for a whole one.
			panic(http.ErrAbortHandler)
		}
	}
	if sse {
		u := c.ev.Usage
		if !event(map[string]any{"type": "speech.audio.done", "usage": map[string]int{
			"input_tokens": u.PromptTokens, "output_tokens": 0, "total_tokens": u.PromptTokens}}) {
			c.ev.Outcome = telemetry.OutcomeClientClosed
			return
		}
	}
	c.ev.Outcome = telemetry.OutcomeOK
}

// transcriptionFields are the accepted form fields besides "file"; those that
// end in "[]" or are "chunking_strategy" are passed on as they are.
var transcriptionFields = []string{"model", "language", "prompt", "response_format", "temperature", "stream",
	"timestamp_granularities[]", "include[]", "keywords[]", "languages[]", "chunking_strategy"}

// readTranscription reads the multipart body into memory. Nothing is written to
// disk. Error messages never echo body content.
func readTranscription(r *http.Request) (*canonical.TranscriptionRequest, *apiError) {
	invalid := func(msg string) (*canonical.TranscriptionRequest, *apiError) {
		e := errInvalidRequest(msg)
		return nil, &e
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		return invalid("The request must be multipart/form-data with a 'file' and a 'model'.")
	}
	req := &canonical.TranscriptionRequest{}
	seen := map[string]bool{}
	mr := multipart.NewReader(r.Body, params["boundary"])
	for parts := 0; ; parts++ {
		part, err := mr.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, bodyReadError(err)
		}
		if parts >= maxFormParts {
			return invalid("The form has too many parts.")
		}
		name := part.FormName()
		if name != "file" && !slices.Contains(transcriptionFields, name) {
			return invalid("The form has a field this gateway does not forward.")
		}
		if seen[name] && !strings.HasSuffix(name, "[]") {
			return invalid("A form field is repeated.")
		}
		seen[name] = true
		data, err := io.ReadAll(part)
		if err != nil {
			return nil, bodyReadError(err)
		}
		if name == "file" {
			req.Audio, req.Filename, req.ContentType = data, part.FileName(), part.Header.Get("Content-Type")
			continue
		}
		if len(data) > maxFormValue {
			return invalid("A form field is too long.")
		}
		v := string(data)
		switch name {
		case "model":
			req.Model = v
		case "language":
			req.Language = v
		case "prompt":
			req.Prompt = v
		case "response_format":
			req.Format = v
		case "temperature":
			if v != "" && v != "0" {
				req.Temperature = &v
			}
		case "stream":
			if v != "false" {
				return invalid("Streaming transcription is not supported.")
			}
		default:
			if req.Extra == nil {
				req.Extra = map[string][]string{}
			}
			req.Extra[name] = append(req.Extra[name], v)
		}
	}
	// Reach the end of the body: it enforces the size cap and lifts the read
	// deadline.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, bodyReadError(err)
	}
	switch {
	case req.Model == "":
		return invalid("'model' is required.")
	case len(req.Audio) == 0:
		return invalid("'file' is required.")
	case req.Format != "" && req.Format != "json" && req.Format != "text" && req.Format != "verbose_json":
		return invalid("'response_format' must be json, text or verbose_json.")
	}
	return req, nil
}

// bodyReadError is readBody's error for a failure found while parsing.
func bodyReadError(err error) *apiError {
	_, e := readBody(errReader{err})
	return e
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// guardAudio applies the input rules to a transcription: the audio cannot be
// read, so any rule that does not allow that refuses the request.
func (c *call) guardAudio(eff *policy.Effective, req *canonical.TranscriptionRequest) bool {
	c.setGuards(eff)
	rep, err := c.guard.OpaqueInput()
	if err != nil {
		c.note("input", "blocked")
		c.reject(errGuardInput)
		return false
	}
	c.noteReport("input", rep, "blocked")
	// No check can read audio either: each follows its failure setting.
	if specs := c.inputChecks(); len(specs) > 0 {
		res := c.h.checker.Run(c.r.Context(), specs, guardcheck.DirRequest, nil, true)
		if !c.applyChecks("input", res, "blocked") {
			c.reject(errCheckInput)
			return false
		}
	} else if !c.guard.HasInput() {
		return true
	}
	// The text fields sent along can be checked.
	raw, err := json.Marshal(map[string]any{"prompt": req.Prompt, "keywords": req.Extra["keywords[]"]})
	if err != nil {
		c.reject(errGuardInput)
		return false
	}
	out, ok := c.guardInput(eff, raw)
	if !ok {
		return false
	}
	var checked struct {
		Prompt   string   `json:"prompt"`
		Keywords []string `json:"keywords"`
	}
	if json.Unmarshal(out, &checked) != nil {
		c.reject(errGuardInput)
		return false
	}
	req.Prompt = checked.Prompt
	if checked.Keywords != nil {
		req.Extra["keywords[]"] = checked.Keywords
	}
	return true
}

// serveTranscription handles POST /v1/audio/transcriptions.
func (h *chatHandler) serveTranscription(w http.ResponseWriter, r *http.Request) {
	c := h.newCall(w, r, canonical.SurfaceTranscriptions)
	c.unit = pricing.UnitTranscription
	defer c.finish()

	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}
	c.noCapture()
	req, apiErr := readTranscription(c.r)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	tags, ok := c.metadataAndModel(eff, req.Model)
	if !ok || !c.guardAudio(eff, req) {
		return
	}
	plan, in, ok := c.routeFor(snap, key, eff, tags, req.Model, provider.CapTranscription, false)
	if !ok {
		return
	}
	// The length is unknown until the provider answers: reserve the longest the
	// upload can plausibly be.
	millis := int64(len(req.Audio) / audioBytesPerMS)
	rates, providers, _ := h.planPricing(plan)
	tokens := 0
	if slices.ContainsFunc(rates, func(r pricing.Rates) bool { return r.Priced() }) {
		tokens = int(millis * audioTokensPerS / 1000)
	}
	plan, ok = c.admit(snap, key, req.Model, plan, in, policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff, Rates: rates, Providers: providers,
		NoOutput: true, Unit: c.unit, InputTokens: tokens, AudioMillis: millis,
	})
	if !ok {
		return
	}

	var resp *canonical.TranscriptionResponse
	res, ok := c.runPlan(key, req.Model, plan, c.limited(snap, nil, func(ctx context.Context, l *router.Leaf) error {
		c.bindLeaf(l)
		up := *req // shared across attempts: copy, then rewrite the model
		up.Model = l.Model.UpstreamID
		var err error
		resp, err = h.targets.get(snap, l.Provider).transcriber.Transcribe(ctx, &up)
		return err
	}))
	if !ok {
		return
	}
	res.Cancel()
	c.transcriptionReply(res.Leaf, req, resp, millis, tokens)
}

// transcriptionReply settles usage and renders the transcript.
func (c *call) transcriptionReply(l *router.Leaf, req *canonical.TranscriptionRequest, resp *canonical.TranscriptionResponse, estMillis int64, estTokens int) {
	var u canonical.Usage
	src := telemetry.UsageProvider
	if resp.Usage != nil {
		u = *resp.Usage
	}
	u.AudioMillis = resp.DurationMillis
	// Charge the estimate for what the model is priced by and the provider did
	// not report.
	byMinute := c.priced && (!c.rates.Priced() || c.rates.PerMinute > 0)
	switch {
	case byMinute && u.AudioMillis <= 0:
		u.AudioMillis, src = estMillis, telemetry.UsageEstimated
	case !byMinute && c.priced && u.PromptTokens+u.CompletionTokens == 0:
		u.PromptTokens, u.TotalTokens, src = estTokens, estTokens, telemetry.UsageEstimated
	}
	c.setUsage(u, src)

	text, ok := c.guardText(resp.Text)
	if !ok {
		return
	}
	// The provider's own body repeats the text in places the rules do not read,
	// so it is used only when there are no output rules.
	body := resp.Body
	if c.guard.Fragments().HasOutput() || acts(c.outputChecks()) {
		body = nil
	}
	contentType := "application/json"
	var err error
	switch req.Format {
	case "text":
		contentType, body = "text/plain; charset=utf-8", []byte(text+"\n")
	case "verbose_json":
		if body == nil {
			body, err = json.Marshal(map[string]any{"task": "transcribe", "language": resp.Language,
				"duration": float64(resp.DurationMillis) / 1000, "text": text})
		}
	default:
		if body == nil {
			body, err = json.Marshal(map[string]string{"text": text})
		}
	}
	if err != nil {
		c.reject(apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an unreadable response."})
		return
	}
	c.sendReply(l, contentType, body)
}
