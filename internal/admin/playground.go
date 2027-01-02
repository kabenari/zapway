package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// PlaygroundRunner runs one request through the data plane in process.
// *dataplane.Gateway satisfies it.
type PlaygroundRunner interface {
	RunAsKey(ctx context.Context, w http.ResponseWriter, r dataplane.JobRequest) (telemetry.Event, error)
	RunPlayground(ctx context.Context, w http.ResponseWriter, r dataplane.PlaygroundRequest) (telemetry.Event, error)
}

// playgroundWriteTimeout bounds each write of a playground stream. It replaces
// the server's WriteTimeout for this route only, so a long stream survives and
// a stuck client is still dropped.
const playgroundWriteTimeout = 60 * time.Second

const (
	codeKeyInactive = "key_inactive"
	codeUnavailable = "unavailable"
)

type playgroundInfoDTO struct {
	DataPlaneURL string `json:"data_plane_url"`
}

func (a *api) getPlaygroundInfo(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, playgroundInfoDTO{DataPlaneURL: a.publicURL})
	return nil
}

type playgroundMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// playgroundChat is the subset of a chat request the playground sends. Tools
// and images are not part of it.
type playgroundChat struct {
	Model               string               `json:"model"`
	Messages            []playgroundMessage  `json:"messages"`
	Temperature         *float64             `json:"temperature"`
	TopP                *float64             `json:"top_p"`
	MaxTokens           *int                 `json:"max_tokens"`
	MaxCompletionTokens *int                 `json:"max_completion_tokens"`
	Stop                canonical.StringList `json:"stop"`
}

type playgroundRunRequest struct {
	KeyID    string            `json:"key_id"`
	ConfigID string            `json:"config_id"`
	Metadata map[string]string `json:"metadata"`
	Request  playgroundChat    `json:"request"`
}

func (p playgroundChat) canonical() (*canonical.ChatRequest, error) {
	if p.Model == "" {
		return nil, badRequest("request.model is required")
	}
	if len(p.Messages) == 0 {
		return nil, badRequest("request.messages must be a non-empty array")
	}
	msgs := make([]canonical.Message, len(p.Messages))
	for i, m := range p.Messages {
		switch role := canonical.Role(m.Role); role {
		case canonical.RoleSystem, canonical.RoleDeveloper, canonical.RoleUser, canonical.RoleAssistant:
			msgs[i] = canonical.Message{Role: role, Content: canonical.TextContent(m.Content)}
		default:
			return nil, badRequest("request.messages role must be system, developer, user or assistant")
		}
	}
	return &canonical.ChatRequest{
		Model: p.Model, Messages: msgs, Temperature: p.Temperature, TopP: p.TopP,
		MaxTokens: p.MaxTokens, MaxCompletionTokens: p.MaxCompletionTokens, Stop: p.Stop,
	}, nil
}

// playgroundTrace is the last frame of a playground stream. It holds metadata
// only: nothing is stored and no body text is in it.
type playgroundTrace struct {
	TraceID     string          `json:"trace_id"`
	Provider    string          `json:"provider"`
	Model       string          `json:"model"`
	Outcome     string          `json:"outcome"`
	ErrorKind   string          `json:"error_kind"`
	Status      int             `json:"status"`
	TTFBMs      int64           `json:"ttfb_ms"`
	LatencyMs   int64           `json:"latency_ms"`
	Usage       playgroundUsage `json:"usage"`
	UsageSource string          `json:"usage_source"`
	CostUSD     string          `json:"cost_usd"`
	Priced      bool            `json:"priced"`
	Attempts    int             `json:"attempts"`
	Fallbacks   int             `json:"fallbacks"`
}

type playgroundUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

func toPlaygroundTrace(ev telemetry.Event) playgroundTrace {
	t := playgroundTrace{
		TraceID: ev.TraceID, Provider: ev.ProviderSlug, Model: ev.Model,
		Outcome: string(ev.Outcome), ErrorKind: ev.ErrorKind, Status: ev.Status,
		TTFBMs: ev.TTFB.Milliseconds(), LatencyMs: ev.Latency.Milliseconds(),
		Usage:       playgroundUsage{PromptTokens: ev.Usage.PromptTokens, CompletionTokens: ev.Usage.CompletionTokens},
		UsageSource: string(ev.UsageSource), Priced: ev.Priced, Attempts: ev.Attempts, Fallbacks: ev.Fallbacks,
	}
	if ev.Priced {
		t.CostUSD = pricing.FormatUSD(ev.CostNanoUSD)
	}
	return t
}

// deadlineWriter moves the connection's write deadline forward before every
// write.
type deadlineWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

func (w deadlineWriter) WriteHeader(code int) {
	w.Header().Set("Cache-Control", "no-store") // the data plane says no-cache
	w.ResponseWriter.WriteHeader(code)
}

func (w deadlineWriter) Write(b []byte) (int, error) {
	// ErrNotSupported (a test recorder) leaves the server's own deadline.
	_ = w.rc.SetWriteDeadline(time.Now().Add(playgroundWriteTimeout))
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController flush the underlying writer.
func (w deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// mayRunAs checks that the caller may spend as this key or config, and that
// there is a data plane to run it.
func (a *api) mayRunAs(ctx context.Context, keyID, configID string) error {
	if principalFrom(ctx).User.Role != store.RoleAdmin {
		// A config run has no key, so only the org's limits would apply.
		if configID != "" {
			return forbidden("only an administrator may run a config; use one of your keys")
		}
		// orgKey reports a key that is not the caller's as not found.
		if _, err := a.orgKey(ctx, a.st, keyID); err != nil {
			return err
		}
	}
	if a.playground == nil {
		return apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "the playground is not available"}
	}
	return nil
}

// playgroundError maps an error returned before anything was written.
func playgroundError(err error) error {
	var blocked *dataplane.BlockedError
	switch {
	case errors.As(err, &blocked):
		return apiError{Status: http.StatusConflict, Code: blocked.Code, Message: blocked.Message}
	case errors.Is(err, dataplane.ErrKeyNotFound), errors.Is(err, dataplane.ErrConfigNotFound):
		return notFound()
	case errors.Is(err, dataplane.ErrKeyInactive):
		return apiError{Status: http.StatusConflict, Code: codeKeyInactive, Message: "the key is disabled or expired"}
	}
	return err
}

// previewValues is how much of a vector the playground shows.
const previewValues = 8

type playgroundEmbedRequest struct {
	KeyID    string            `json:"key_id"`
	ConfigID string            `json:"config_id"`
	Metadata map[string]string `json:"metadata"`
	Model    string            `json:"model"`
	Input    string            `json:"input"`
}

type playgroundEmbedding struct {
	Trace      playgroundTrace `json:"trace"`
	Dimensions int             `json:"dimensions"`
	Preview    []float64       `json:"preview"`
}

// bufferedResponse collects the data plane's reply to an embeddings run.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(code int)        { b.status = code }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }

// runPlaygroundEmbedding embeds one text as a key or a config. The vector stays
// here: the reply holds its size and first values.
func (a *api) runPlaygroundEmbedding(w http.ResponseWriter, r *http.Request) error {
	var req playgroundEmbedRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if (req.KeyID == "") == (req.ConfigID == "") {
		return badRequest("set exactly one of key_id and config_id")
	}
	if req.Model == "" || req.Input == "" {
		return badRequest("model and input are required")
	}
	user := principalFrom(r.Context()).User
	if err := a.mayRunAs(r.Context(), req.KeyID, req.ConfigID); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"model": req.Model, "input": req.Input})
	if err != nil {
		return err
	}
	out := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	ctx, cancel := context.WithTimeout(r.Context(), modelTestTimeout)
	defer cancel()
	ev, err := a.playground.RunPlayground(ctx, out, dataplane.PlaygroundRequest{
		OrgID: user.OrgID, UserID: user.ID, KeyID: req.KeyID, ConfigID: req.ConfigID,
		Metadata: req.Metadata, Embeddings: body, TraceID: traceIDFrom(r.Context()),
	})
	if err != nil {
		return playgroundError(err)
	}
	a.log.Info("playground embedding", "trace_id", ev.TraceID, "user_id", user.ID,
		"key_id", req.KeyID, "config_id", req.ConfigID, "outcome", string(ev.Outcome))

	// A rejection is passed on with the data plane's status and error body.
	if out.status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(out.status)
		_, _ = w.Write(out.body.Bytes())
		return nil
	}
	var reply struct {
		Data []struct {
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	res := playgroundEmbedding{Trace: toPlaygroundTrace(ev), Preview: []float64{}}
	if json.Unmarshal(out.body.Bytes(), &reply) == nil && len(reply.Data) > 0 {
		var vector []float64
		if json.Unmarshal(reply.Data[0].Embedding, &vector) == nil {
			res.Dimensions = len(vector)
			res.Preview = append(res.Preview, vector[:min(len(vector), previewValues)]...)
		}
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// runPlayground streams one playground column: the data plane's chunk frames
// unchanged, then a gw.trace frame.
func (a *api) runPlayground(w http.ResponseWriter, r *http.Request) error {
	var req playgroundRunRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if (req.KeyID == "") == (req.ConfigID == "") {
		return badRequest("set exactly one of key_id and config_id")
	}
	chat, err := req.Request.canonical()
	if err != nil {
		return err
	}
	user := principalFrom(r.Context()).User
	if err := a.mayRunAs(r.Context(), req.KeyID, req.ConfigID); err != nil {
		return err
	}

	rc := http.NewResponseController(w)
	// Cleared while the upstream is silent; each write then sets its own.
	_ = rc.SetWriteDeadline(time.Time{})
	out := deadlineWriter{ResponseWriter: w, rc: rc}

	ev, err := a.playground.RunPlayground(r.Context(), out, dataplane.PlaygroundRequest{
		OrgID: user.OrgID, UserID: user.ID, KeyID: req.KeyID, ConfigID: req.ConfigID,
		Metadata: req.Metadata, Chat: chat, TraceID: traceIDFrom(r.Context()),
	})
	if err != nil {
		_ = rc.SetWriteDeadline(time.Now().Add(playgroundWriteTimeout))
		return playgroundError(err)
	}
	// Ids only, never messages or metadata values.
	a.log.Info("playground run", "trace_id", ev.TraceID, "user_id", user.ID,
		"key_id", req.KeyID, "config_id", req.ConfigID, "outcome", string(ev.Outcome))

	// A rejection before the first byte is already a complete error response.
	if w.Header().Get("Content-Type") != "text/event-stream" || ev.Outcome == telemetry.OutcomeClientClosed {
		return nil
	}
	b, err := json.Marshal(toPlaygroundTrace(ev))
	if err != nil {
		return nil //nolint:nilerr // the stream is already out; nothing useful to add
	}
	if _, err := out.Write(append(append([]byte("event: gw.trace\ndata: "), b...), '\n', '\n')); err == nil {
		_ = rc.Flush()
	}
	return nil
}
