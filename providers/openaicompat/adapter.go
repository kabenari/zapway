package openaicompat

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
)

//go:embed manifest.yaml
var manifestYAML []byte

var genericManifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("openaicompat: embedded manifest is invalid: %v", err))
	}
	return m
})

// TokenParam names the upstream field that carries the output-token limit.
type TokenParam string

// Output-limit field names.
const (
	// ParamMaxTokens is understood by most compatible servers.
	ParamMaxTokens TokenParam = "max_tokens"
	// ParamMaxCompletionTokens is what current OpenAI models require.
	ParamMaxCompletionTokens TokenParam = "max_completion_tokens"
)

// Options is what a concrete provider type supplies to the shared adapter.
type Options struct {
	// Manifest is required; its ID becomes the registry type.
	Manifest provider.Manifest
	// MaxTokensParam is the default for this type; the "max_tokens_param"
	// setting overrides it. The zero value means ParamMaxTokens.
	MaxTokensParam TokenParam
	// ErrorMapper maps a non-2xx reply. Nil means DefaultMapError.
	ErrorMapper func(resp *http.Response, body []byte) *gwerr.Error
	// ChatPath returns the request path plus optional raw query that replaces
	// "/chat/completions" for one call. model is the canonical request's Model
	// (the upstream id). Nil means "/chat/completions".
	ChatPath func(model string) string
	// EmbeddingsPath is ChatPath for "/embeddings": a path plus optional raw
	// query for one embeddings call. Nil means "/embeddings".
	EmbeddingsPath func(model string) string
	// Authorize sets the auth headers for one attempt, replacing the default
	// "Authorization: Bearer <secret>". cred is the zero Credential when the auth
	// mode has no secret field. It may make a network call (a token fetch)
	// bounded by ctx. A *gwerr.Error is returned as is; a context error is
	// returned unclassified; any other error becomes gwerr.KindUpstream.
	Authorize func(ctx context.Context, h http.Header, cred provider.Credential) error
}

// Adapter implements provider.Provider for OpenAI Chat Completions servers.
// It is immutable after Init and safe for concurrent use.
type Adapter struct {
	opts     Options
	baseURL  string
	secret   bool
	settings settings
	client   *http.Client
	creds    provider.CredentialPool
	log      *slog.Logger
}

var _ provider.Provider = (*Adapter)(nil)

// New returns an unconfigured adapter for o. It is what concrete provider
// types wrap in their own factory.
func New(o Options) *Adapter { return &Adapter{opts: o} }

// Factory returns the generic "openai-compatible" adapter. It is what
// register.go registers.
func Factory() provider.Provider { return New(Options{Manifest: genericManifest()}) }

// Manifest returns the manifest the adapter was built with.
func (a *Adapter) Manifest() provider.Manifest { return a.opts.Manifest }

// Init validates cfg and prepares the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	m := a.opts.Manifest
	base := cfg.BaseURL
	if base == "" {
		base = m.DefaultBaseURL
	}
	if base == "" {
		return fmt.Errorf("init: base_url is required: %w", provider.ErrInvalidConfig)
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
	s, err := parseSettings(mode, cfg.Settings, a.opts.MaxTokensParam)
	if err != nil {
		return err
	}

	client := &http.Client{Transport: http.DefaultTransport}
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		client = &c
	}
	// Never follow redirects: the Authorization header must not reach a host
	// the admin did not set.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default().With("provider", cfg.Slug)
	}
	a.baseURL = strings.TrimRight(base, "/")
	a.secret = mode.HasSecretField()
	a.settings = s
	a.client = client
	a.creds = creds
	a.log = logger
	return nil
}

// MapError normalises a non-2xx reply with the configured mapper.
func (a *Adapter) MapError(resp *http.Response, body []byte) *gwerr.Error {
	if a.opts.ErrorMapper != nil {
		return a.opts.ErrorMapper(resp, body)
	}
	return DefaultMapError(resp, body)
}

// send picks a credential (when the mode has a secret field), sets headers,
// performs the request and maps a non-2xx reply through the error mapper. It
// returns the open 2xx response and the credential id used.
func (a *Adapter) send(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, string, error) {
	return a.sendTyped(ctx, method, path, "application/json", body, accept)
}

// sendTyped is send with a body that is not JSON.
func (a *Adapter) sendTyped(ctx context.Context, method, path, contentType string, body []byte, accept string) (*http.Response, string, error) {
	var cred provider.Credential
	if a.secret {
		c, err := a.creds.Pick(ctx)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, "", cerr
			}
			return nil, "", gwerr.Wrap(gwerr.KindAuth, err)
		}
		cred = c
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, rd)
	if err != nil {
		return nil, cred.ID, gwerr.Wrap(gwerr.KindUpstream, err)
	}
	if body != nil {
		hreq.Header.Set("Content-Type", contentType)
	}
	hreq.Header.Set("Accept", accept)
	hreq.Header.Set("User-Agent", "zapway")
	switch {
	case a.opts.Authorize != nil:
		if aerr := a.opts.Authorize(ctx, hreq.Header, cred); aerr != nil {
			return nil, cred.ID, classifyAuthorize(ctx, aerr)
		}
	case a.secret:
		hreq.Header.Set("Authorization", "Bearer "+cred.Secret.Reveal())
	}
	if a.settings.Organization != "" {
		hreq.Header.Set("OpenAI-Organization", a.settings.Organization)
	}
	if a.settings.Project != "" {
		hreq.Header.Set("OpenAI-Project", a.settings.Project)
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

// classifyAuthorize turns an Authorize hook failure into what send returns:
// a *gwerr.Error as is, a context error unclassified, anything else upstream.
func classifyAuthorize(ctx context.Context, err error) error {
	var ge *gwerr.Error
	if errors.As(err, &ge) && ge != nil {
		return ge
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return gwerr.Wrap(gwerr.KindUpstream, err)
}

// chatPath is the path (and optional query) of one chat call.
func (a *Adapter) chatPath(model string) string {
	if a.opts.ChatPath != nil {
		return a.opts.ChatPath(model)
	}
	return "/chat/completions"
}

func (a *Adapter) report(credID string, err error) {
	if a.secret {
		a.creds.Report(credID, err)
	}
}

// Chat sends one non-streaming request.
func (a *Adapter) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	body, err := buildRequest(req, false, a.settings)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindBadRequest, err)
	}
	resp, credID, err := a.send(ctx, http.MethodPost, a.chatPath(req.Model), body, "application/json")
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
// so an error known at open time (status, headers, or an error envelope as the
// first frame) is returned here, before any byte reaches the client.
func (a *Adapter) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	body, err := buildRequest(req, true, a.settings)
	if err != nil {
		return nil, gwerr.Wrap(gwerr.KindBadRequest, err)
	}
	resp, credID, err := a.send(ctx, http.MethodPost, a.chatPath(req.Model), body, "text/event-stream") //nolint:bodyclose // closed by sseStream.Close or below
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st := newSSEStream(resp.Body)
	// Read until one event is queued (a header-only first chunk queues none), so
	// an error that arrives before the first real event is still an open-phase
	// error and can fall back.
	var ferr error
	for len(st.pending) == 0 && ferr == nil {
		ferr = st.fill()
	}
	if ferr != nil && !errors.Is(ferr, io.EOF) {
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

// ListModels calls GET {base}/models. Servers without discovery give
// provider.ErrNotSupported.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.ModelInfo, error) {
	resp, _, err := a.send(ctx, http.MethodGet, "/models", nil, "application/json")
	if err != nil {
		var ge *gwerr.Error
		if errors.As(err, &ge) {
			switch ge.Status {
			case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
				return nil, provider.ErrNotSupported
			}
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSuccessBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, gwerr.FromTransport(err)
	}
	var list struct {
		Data []struct {
			ID          string `json:"id"`
			MaxModelLen int    `json:"max_model_len"`
		} `json:"data"`
	}
	if len(raw) > maxSuccessBody || json.Unmarshal(raw, &list) != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable models list"))
	}
	out := make([]provider.ModelInfo, 0, len(list.Data))
	for _, m := range list.Data {
		out = append(out, provider.ModelInfo{ID: m.ID, DisplayName: m.ID, ContextWindow: m.MaxModelLen})
	}
	return out, nil
}
