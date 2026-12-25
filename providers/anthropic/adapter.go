// Package anthropic is the native Anthropic provider. It speaks the Messages
// API (POST /v1/messages) and translates the canonical chat format to and from
// it, including tool use, thinking blocks, prompt-cache accounting and
// streaming with usage.
//
// # Translation notes
//
// Dropped on the request: seed, presence_penalty, frequency_penalty, tool
// "strict", and citations on request parts. n greater than 1 and
// response_format are rejected with a bad_request error, because dropping them
// silently would change what the caller gets. System and developer messages
// are hoisted into the top-level system field wherever they sit, which moves
// an instruction that came after the first turn. Thinking blocks without a
// signature (for example ones produced by another provider) are dropped,
// because Anthropic rejects unsigned thinking.
//
// On the response, unknown content blocks (server tools) are ignored. Thinking
// tokens are not reported separately by Anthropic, so Usage.ReasoningTokens is
// always 0; they are inside CompletionTokens.
//
// # Streaming
//
// A provisional usage event is emitted at message_start with the input and
// cache counters, so a stream that dies mid-way still settles its input
// tokens (D3). The last usage event is authoritative: it replaces earlier
// ones. Streamed redacted_thinking data and citations have no canonical delta
// field and are dropped on the streaming path only.
//
// MessagesNative (passthrough, D1) is in native.go: the client body is
// forwarded with only the model and stream fields rewritten.
package anthropic

import (
	"bytes"
	"context"
	_ "embed" // manifest.yaml
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	// maxSuccessBody caps a non-streaming success body.
	maxSuccessBody = 32 << 20
	// maxErrorBody caps how much of a non-2xx body is read.
	maxErrorBody = 64 << 10
	// maxModelPages caps ListModels pagination.
	maxModelPages = 5
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("anthropic: embedded manifest is invalid: %v", err))
	}
	return m
})

func init() { provider.Register(New) }

// Adapter implements provider.Provider for the Anthropic Messages API. It is
// immutable after Init and safe for concurrent use.
type Adapter struct {
	baseURL  string
	settings settings
	client   *http.Client
	creds    provider.CredentialPool
	log      *slog.Logger
}

var _ provider.Provider = (*Adapter)(nil)

// New returns an unconfigured Anthropic adapter. It is a provider.Factory.
func New() provider.Provider { return &Adapter{} }

// Manifest returns the Anthropic manifest.
func (a *Adapter) Manifest() provider.Manifest { return manifest() }

// Init validates cfg and prepares the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	m := manifest()
	base := cfg.BaseURL
	if base == "" {
		base = m.DefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("init: base_url must be an absolute http(s) URL without credentials, query or fragment: %w", provider.ErrInvalidConfig)
	}
	mode, ok := m.Mode(cfg.AuthMode)
	if !ok {
		return fmt.Errorf("init: unknown auth mode %q: %w", cfg.AuthMode, provider.ErrInvalidConfig)
	}
	s, err := parseSettings(mode, cfg.Settings)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: http.DefaultTransport}
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		client = &c
	}
	// Never follow redirects: x-api-key must not reach a host the admin did not set.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default().With("provider", cfg.Slug)
	}
	a.baseURL = strings.TrimRight(base, "/")
	a.settings = s
	a.client = client
	a.creds = creds
	a.log = logger
	return nil
}

// MapError normalises a non-2xx reply.
func (a *Adapter) MapError(resp *http.Response, body []byte) *gwerr.Error {
	return mapError(resp, body)
}

// send picks a credential, sets headers, performs the request and maps a
// non-2xx reply. It returns the open 2xx response and the credential id used.
func (a *Adapter) send(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, string, error) {
	return a.sendWith(ctx, method, path, body, accept, nil)
}

// sendWith is send with headers that replace the defaults of the same name.
func (a *Adapter) sendWith(ctx context.Context, method, path string, body []byte, accept string, extra http.Header) (*http.Response, string, error) {
	cred, err := a.creds.Pick(ctx)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, "", cerr
		}
		return nil, "", gwerr.Wrap(gwerr.KindAuth, err)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, rd)
	if err != nil {
		return nil, cred.ID, gwerr.Wrap(gwerr.KindUpstream, errors.New("build request failed"))
	}
	if body != nil {
		hreq.Header.Set("Content-Type", "application/json")
	}
	hreq.Header.Set("Accept", accept)
	hreq.Header.Set("User-Agent", "zapway")
	hreq.Header.Set("x-api-key", cred.Secret.Reveal())
	hreq.Header.Set("anthropic-version", a.settings.Version)
	if a.settings.Beta != "" {
		hreq.Header.Set("anthropic-beta", a.settings.Beta)
	}
	for k, v := range extra {
		hreq.Header[k] = v
	}

	resp, err := a.client.Do(hreq)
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
	mapped := a.MapError(resp, raw)
	a.log.Debug("upstream error", "status", resp.StatusCode, "kind", mapped.Kind)
	return nil, cred.ID, mapped
}

func (a *Adapter) report(credID string, err error) { a.creds.Report(credID, err) }

// Chat sends one non-streaming request.
func (a *Adapter) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	body, err := buildRequest(req, false, a.settings)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, http.MethodPost, "/v1/messages", body, "application/json")
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSuccessBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			a.report(credID, cerr)
			return nil, cerr
		}
		terr := gwerr.FromTransport(err)
		a.report(credID, terr)
		return nil, terr
	}
	if len(raw) > maxSuccessBody {
		terr := gwerr.Wrap(gwerr.KindUpstream, errors.New("response body exceeds the size limit"))
		a.report(credID, terr)
		return nil, terr
	}
	out, err := decodeResponse(raw)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return out, nil
}

// ChatStream opens an SSE stream. It reads the first frame before returning,
// so a status error, or an error frame as the first frame, is returned here,
// before any byte reaches the client.
func (a *Adapter) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	body, err := buildRequest(req, true, a.settings)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, http.MethodPost, "/v1/messages", body, "text/event-stream") //nolint:bodyclose // closed by eventStream.Close or below
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st := newEventStream(resp.Body)
	if ferr := st.prime(); ferr != nil && !errors.Is(ferr, io.EOF) {
		_ = st.Close()
		if cerr := ctx.Err(); cerr != nil {
			ferr = cerr
		}
		a.report(credID, ferr)
		return nil, ferr
	} else if ferr != nil {
		st.err = io.EOF
	}
	a.report(credID, nil)
	return st, nil
}

// ListModels calls GET /v1/models, following pagination for at most
// maxModelPages pages. A server without the endpoint gives provider.ErrNotSupported.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.ModelInfo, error) {
	var out []provider.ModelInfo
	after := ""
	for range maxModelPages {
		path := "/v1/models?limit=1000"
		if after != "" {
			path += "&after_id=" + url.QueryEscape(after)
		}
		resp, credID, err := a.send(ctx, http.MethodGet, path, nil, "application/json")
		if err != nil {
			a.report(credID, err)
			var ge *gwerr.Error
			if errors.As(err, &ge) && (ge.Status == http.StatusNotFound || ge.Status == http.StatusMethodNotAllowed) {
				return nil, provider.ErrNotSupported
			}
			return nil, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxSuccessBody+1))
		_ = resp.Body.Close()
		if rerr != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			return nil, gwerr.FromTransport(rerr)
		}
		var page struct {
			Data []struct {
				ID             string `json:"id"`
				DisplayName    string `json:"display_name"`
				MaxInputTokens int    `json:"max_input_tokens"`
				MaxTokens      int    `json:"max_tokens"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if len(raw) > maxSuccessBody || json.Unmarshal(raw, &page) != nil {
			return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable models list"))
		}
		a.report(credID, nil)
		for _, m := range page.Data {
			name := m.DisplayName
			if name == "" {
				name = m.ID
			}
			out = append(out, provider.ModelInfo{ID: m.ID, DisplayName: name, ContextWindow: m.MaxInputTokens, MaxOutputTokens: m.MaxTokens})
		}
		if !page.HasMore || page.LastID == "" {
			break
		}
		after = page.LastID
	}
	return out, nil
}
