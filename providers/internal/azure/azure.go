// Package azure is the shared wrapper behind the azure-openai and azure-foundry
// provider types. Both speak OpenAI Chat Completions with a different URL shape
// and different auth, so each is a thin layer over providers/openaicompat: this
// package supplies the path, the auth modes (API key, Entra ID client secret,
// Entra ID managed identity) and the Azure error headers.
//
// It sits under providers/internal, so out-of-tree plugins cannot import it.
package azure

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/openaicompat"
)

// Spec is what one Azure provider type supplies.
type Spec struct {
	// Manifest is the type's manifest; its id becomes the registry type.
	Manifest provider.Manifest
	// ChatPath builds the request path from the deployment or model id (already
	// path-escaped) and the effective api-version ("" means omit the query).
	ChatPath func(escapedModel, apiVersion string) string
	// EmbeddingsPath is ChatPath for embeddings. A nil value keeps the type
	// chat-only: Embed returns provider.ErrNotSupported and the manifest must
	// not declare the embeddings capability.
	EmbeddingsPath func(escapedModel, apiVersion string) string
	// DefaultAPIVersion is used when the api_version setting is absent.
	DefaultAPIVersion string
	// DefaultKeyHeader is the default API-key header: "api-key" or "bearer".
	DefaultKeyHeader string
	// AllowBasePath permits a path in the base URL (Foundry's "/models"
	// prefix). Azure OpenAI's base URL is the bare resource endpoint.
	AllowBasePath bool
}

// Option configures an Adapter.
type Option func(*Adapter)

// WithTokenCredentials replaces the azidentity constructors. It is for tests.
func WithTokenCredentials(f TokenCredentialFactory) Option {
	return func(a *Adapter) { a.factory = f }
}

// Adapter implements provider.Provider for one Azure provider type. Manifest,
// ListModels and MapError work before Init; Chat and ChatStream need Init
// first, like every adapter.
type Adapter struct {
	spec    Spec
	factory TokenCredentialFactory
	inner   *openaicompat.Adapter
}

var _ provider.Provider = (*Adapter)(nil)

// New returns an unconfigured adapter for s.
func New(s Spec, opts ...Option) *Adapter {
	a := &Adapter{spec: s, factory: azidentityFactory{}}
	for _, o := range opts {
		o(a)
	}
	return a
}

// Manifest returns the manifest the adapter was built with.
func (a *Adapter) Manifest() provider.Manifest { return a.spec.Manifest }

// Init validates cfg and prepares the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	m := a.spec.Manifest
	mode, ok := m.Mode(cfg.AuthMode)
	if !ok {
		return fmt.Errorf("init: unknown auth mode %q: %w", cfg.AuthMode, provider.ErrInvalidConfig)
	}
	s, rest, err := parseSettings(a.spec, mode, cfg.Settings)
	if err != nil {
		return err
	}
	if err := a.checkBaseURL(cfg.BaseURL); err != nil {
		return err
	}
	auth, err := newAuthorizer(mode.ID, s, a.factory, cfg.HTTPClient)
	if err != nil {
		return err
	}
	apiVersion := s.APIVersion
	opts := openaicompat.Options{
		Manifest:       m,
		MaxTokensParam: maxTokensDefault(mode),
		ErrorMapper:    mapError,
		ChatPath: func(model string) string {
			return a.spec.ChatPath(url.PathEscape(model), apiVersion)
		},
		Authorize: auth.authorize,
	}
	if a.spec.EmbeddingsPath != nil {
		opts.EmbeddingsPath = func(model string) string {
			return a.spec.EmbeddingsPath(url.PathEscape(model), apiVersion)
		}
	}
	inner := openaicompat.New(opts)
	icfg := cfg
	icfg.AuthMode = mode.ID
	icfg.Settings = rest
	if err := inner.Init(icfg, creds); err != nil {
		return err
	}
	a.inner = inner
	return nil
}

// maxTokensDefault is the mode's max_tokens_param default, or max_tokens.
func maxTokensDefault(mode provider.AuthMode) openaicompat.TokenParam {
	for _, f := range mode.Fields {
		if f.Name == "max_tokens_param" && f.Default != "" {
			return openaicompat.TokenParam(f.Default)
		}
	}
	return openaicompat.ParamMaxTokens
}

// checkBaseURL enforces https (http only for a loopback host, so a token or key
// never travels in clear text to a remote host) and the base-path rule.
func (a *Adapter) checkBaseURL(base string) error {
	if base == "" {
		return fmt.Errorf("init: base_url is required: %w", provider.ErrInvalidConfig)
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return fmt.Errorf("init: base_url must be an absolute https URL: %w", provider.ErrInvalidConfig)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return fmt.Errorf("init: base_url must use https (http is allowed only for a loopback host): %w", provider.ErrInvalidConfig)
		}
	default:
		return fmt.Errorf("init: base_url must be an absolute https URL: %w", provider.ErrInvalidConfig)
	}
	if !a.spec.AllowBasePath && strings.Trim(u.Path, "/") != "" {
		return fmt.Errorf("init: base_url must be the bare resource endpoint without a path: %w", provider.ErrInvalidConfig)
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var errNotInitialised = fmt.Errorf("azure: adapter used before Init: %w", provider.ErrInvalidConfig)

// Chat sends one non-streaming request.
func (a *Adapter) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	if a.inner == nil {
		return nil, errNotInitialised
	}
	return a.inner.Chat(ctx, req)
}

var _ provider.Embedder = (*Adapter)(nil)

// Embed sends one embeddings request. A type whose Spec has no EmbeddingsPath
// returns provider.ErrNotSupported.
func (a *Adapter) Embed(ctx context.Context, req *canonical.EmbeddingRequest) (*canonical.EmbeddingResponse, error) {
	if a.spec.EmbeddingsPath == nil {
		return nil, provider.ErrNotSupported
	}
	if a.inner == nil {
		return nil, errNotInitialised
	}
	return a.inner.Embed(ctx, req)
}

// ForwardResponses passes a Responses body through to path. A type that does
// not offer it simply does not implement provider.ResponsesNative.
func (a *Adapter) ForwardResponses(ctx context.Context, path string, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	if a.inner == nil {
		return nil, errNotInitialised
	}
	return a.inner.ForwardResponses(ctx, path, req)
}

// ForwardResponsesStream is the streaming form of ForwardResponses.
func (a *Adapter) ForwardResponsesStream(ctx context.Context, path string, req *provider.NativeRequest) (provider.NativeStream, error) {
	if a.inner == nil {
		return nil, errNotInitialised
	}
	return a.inner.ForwardResponsesStream(ctx, path, req)
}

// ChatStream opens an SSE stream; errors known at open time are returned here.
func (a *Adapter) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	if a.inner == nil {
		return nil, errNotInitialised
	}
	return a.inner.ChatStream(ctx, req)
}

// ListModels returns provider.ErrNotSupported without a network call. Azure
// OpenAI deployments are listed on the management plane, not the data plane,
// and Foundry's model-listing shape is not verified (model import is WI-24).
func (a *Adapter) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, provider.ErrNotSupported
}

// MapError normalises a non-2xx reply, including Azure's retry-after-ms headers.
func (a *Adapter) MapError(resp *http.Response, body []byte) *gwerr.Error {
	return mapError(resp, body)
}
