// Package providertest holds a small, real provider (Fake) that speaks a
// trivial JSON/SSE protocol over HTTP. It exists to prove the conformance
// harness: the Fake passes it, and each injectable Fault makes it fail the
// check that should catch it. It registers itself nowhere.
package providertest

import (
	"bufio"
	"bytes"
	"context"
	_ "embed" // manifest.yaml
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("providertest: embedded manifest is invalid: %v", err))
	}
	return m
})

// Fault switches in one defect at a time, for the harness self-tests.
type Fault string

// Faults.
const (
	FaultNone          Fault = ""
	FaultWrongKind     Fault = "wrong_kind"     // 429 is mapped to bad_request
	FaultLeakSecret    Fault = "leak_secret"    // error messages include the credential
	FaultIgnoreContext Fault = "ignore_context" // the upstream call uses context.Background()
	FaultDropUsage     Fault = "drop_usage"     // usage is zeroed
	FaultTypedNil      Fault = "typed_nil"      // success returns a nil *gwerr.Error as error
	FaultMutateRequest Fault = "mutate_request" // the caller's request is modified
)

const maxErrorBody = 64 << 10

// Fake is a provider over HTTP: POST {BaseURL}/chat with the canonical request.
type Fake struct {
	// Fault injects a defect; it is used only by the harness self-tests.
	Fault Fault

	baseURL string
	secret  bool
	client  *http.Client
	creds   provider.CredentialPool
}

var _ provider.Provider = (*Fake)(nil)

// New returns an unconfigured Fake. It is a provider.Factory.
func New() provider.Provider { return &Fake{} }

// WithFault returns a Factory whose providers carry the given fault.
func WithFault(f Fault) provider.Factory {
	return func() provider.Provider { return &Fake{Fault: f} }
}

// Manifest returns the embedded manifest.
func (*Fake) Manifest() provider.Manifest { return manifest() }

// Init configures the Fake. It makes no network calls.
func (f *Fake) Init(cfg provider.Config, creds provider.CredentialPool) error {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("init: base_url %q: %w", cfg.BaseURL, provider.ErrInvalidConfig)
	}
	mode, ok := manifest().Mode(cfg.AuthMode)
	if !ok {
		return fmt.Errorf("init: auth mode %q: %w", cfg.AuthMode, provider.ErrInvalidConfig)
	}
	f.baseURL = strings.TrimRight(cfg.BaseURL, "/")
	f.secret = mode.HasSecretField()
	f.creds = creds
	f.client = cfg.HTTPClient
	if f.client == nil {
		f.client = &http.Client{}
	}
	return nil
}

// ListModels is not supported by the Fake.
func (*Fake) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, provider.ErrNotSupported
}

// MapError normalises a non-2xx reply of shape {"error":{"code","message"}}.
func (f *Fake) MapError(resp *http.Response, body []byte) *gwerr.Error {
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &env)
	e := gwerr.FromStatus(resp.StatusCode, resp.Header, env.Error.Code, env.Error.Message)
	if f.Fault == FaultWrongKind && resp.StatusCode == http.StatusTooManyRequests {
		e.Kind = gwerr.KindBadRequest
	}
	return e
}

// do sends one request. On a non-2xx reply it returns the mapped error.
func (f *Fake) do(ctx context.Context, req *canonical.ChatRequest, stream bool) (*http.Response, string, error) {
	var cred provider.Credential
	if f.secret {
		c, err := f.creds.Pick(ctx)
		if err != nil {
			return nil, "", gwerr.Wrap(gwerr.KindAuth, err)
		}
		cred = c
	}
	wire := *req // a copy: the caller's request is shared across fallback attempts
	if stream {
		wire.Stream = true
		wire.StreamOptions = &canonical.StreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, cred.ID, gwerr.Wrap(gwerr.KindBadRequest, err)
	}
	if f.Fault == FaultMutateRequest {
		req.User = "mutated-by-fake"
	}
	callCtx := ctx
	if f.Fault == FaultIgnoreContext {
		callCtx = context.Background()
	}
	hreq, err := http.NewRequestWithContext(callCtx, http.MethodPost, f.baseURL+"/chat", bytes.NewReader(body))
	if err != nil {
		return nil, cred.ID, gwerr.Wrap(gwerr.KindUpstream, err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	if f.secret {
		hreq.Header.Set("Authorization", "Bearer "+cred.Secret.Reveal())
	}
	resp, err := f.client.Do(hreq)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cred.ID, cerr // the caller gave up; not a provider failure
		}
		return nil, cred.ID, gwerr.FromTransport(err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, cred.ID, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	mapped := f.MapError(resp, raw)
	if f.Fault == FaultLeakSecret {
		mapped.Message += " (credential " + cred.Secret.Reveal() + ")"
	}
	return nil, cred.ID, mapped
}

func (f *Fake) report(id string, err error) {
	if f.secret {
		f.creds.Report(id, err)
	}
}

// Chat sends one non-streaming request.
func (f *Fake) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	resp, credID, err := f.do(ctx, req, false)
	if err != nil {
		f.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out canonical.ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		derr := gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("decode response: %w", err))
		f.report(credID, derr)
		return nil, derr
	}
	f.report(credID, nil)
	if f.Fault == FaultDropUsage {
		out.Usage = nil
	}
	if f.Fault == FaultTypedNil {
		var typedNil *gwerr.Error
		return &out, typedNil
	}
	return &out, nil
}

// ChatStream opens an SSE stream. Non-2xx replies are returned here, before any event.
func (f *Fake) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	resp, credID, err := f.do(ctx, req, true) //nolint:bodyclose // the body is closed by sseStream.Close
	if err != nil {
		f.report(credID, err)
		return nil, err
	}
	f.report(credID, nil)
	st := &sseStream{body: resp.Body, r: bufio.NewReader(resp.Body), dropUsage: f.Fault == FaultDropUsage}
	if f.Fault == FaultTypedNil {
		var typedNil *gwerr.Error
		return st, typedNil
	}
	return st, nil
}

// wireEvent is the Fake's SSE event shape.
type wireEvent struct {
	Type         canonical.EventType    `json:"type"`
	ID           string                 `json:"id"`
	Model        string                 `json:"model"`
	Choice       int                    `json:"choice"`
	FinishReason canonical.FinishReason `json:"finish_reason"`
	Usage        *canonical.Usage       `json:"usage"`
	Delta        *struct {
		Role               canonical.Role `json:"role"`
		Text               string         `json:"text"`
		Reasoning          string         `json:"reasoning"`
		ReasoningSignature string         `json:"reasoning_signature"`
		ToolCall           *struct {
			Index     int    `json:"index"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"tool_call"`
	} `json:"delta"`
}

func (w *wireEvent) event() canonical.Event {
	ev := canonical.Event{
		Type: w.Type, ID: w.ID, Model: w.Model, Choice: w.Choice,
		FinishReason: w.FinishReason, Usage: w.Usage,
	}
	if d := w.Delta; d != nil {
		ev.Delta = canonical.Delta{
			Role: d.Role, Text: d.Text, Reasoning: d.Reasoning, ReasoningSignature: d.ReasoningSignature,
		}
		if tc := d.ToolCall; tc != nil {
			ev.Delta.ToolCall = &canonical.ToolCallDelta{Index: tc.Index, ID: tc.ID, Name: tc.Name, Arguments: tc.Arguments}
		}
	}
	return ev
}

// sseStream decodes "data: <event JSON>" lines, ended by "data: [DONE]".
type sseStream struct {
	body      io.ReadCloser
	r         *bufio.Reader
	dropUsage bool
	err       error // sticky: io.EOF or a *gwerr.Error
	closeOnce sync.Once
}

func (s *sseStream) Next(ctx context.Context) (canonical.Event, error) {
	for {
		if s.err != nil {
			return canonical.Event{}, s.err
		}
		if err := ctx.Err(); err != nil {
			return canonical.Event{}, err
		}
		line, err := s.r.ReadString('\n')
		if err != nil && line == "" {
			if cerr := ctx.Err(); cerr != nil {
				return canonical.Event{}, cerr
			}
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF // the stream ended without [DONE]
			}
			s.err = gwerr.FromTransport(err)
			return canonical.Event{}, s.err
		}
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			s.err = io.EOF
			return canonical.Event{}, io.EOF
		}
		var w wireEvent
		if err := json.Unmarshal([]byte(data), &w); err != nil {
			s.err = gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("decode event: %w", err))
			return canonical.Event{}, s.err
		}
		if s.dropUsage && w.Type == canonical.EventUsage {
			continue
		}
		return w.event(), nil
	}
}

func (s *sseStream) Close() error {
	var err error
	s.closeOnce.Do(func() { err = s.body.Close() })
	return err
}
