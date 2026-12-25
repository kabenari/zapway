// Package vertex is the Google Vertex AI provider. Gemini models go through
// generateContent and streamGenerateContent, Claude models through rawPredict
// and streamRawPredict, both for canonical chat and as an adapter-level
// provider.MessagesNative. Three auth modes are supported: a service-account
// JSON key, Application Default Credentials (the recommended production
// default) and service-account impersonation. The adapter implements
// provider.ConnectionTester, which reports the Google identity that was
// resolved.
//
// # Translation
//
// The Gemini body is the generateContent JSON of the AI Studio adapter and the
// Claude body is the Anthropic Messages JSON, so both reuse those translators
// through the exported wrappers in providers/gemini and providers/anthropic
// (codec.go in each). Importing this package therefore also links, and
// registers, the gemini and anthropic types, as importing openaicompat
// registers openai-compatible.
//
// The publisher is picked from the upstream model id in req.Model: claude-* is
// Anthropic and every other bare id is Google. An explicit google/ or
// anthropic/ prefix wins and any other publisher is a bad_request error. The
// adapter never parses slugs.
//
// # Credentials
//
// service_account_key keeps the key JSON in the credential pool and is parsed
// strictly (service_account type, Google token endpoint only). adc and
// impersonation hold no secret and never call Pick. Access tokens are cached
// per provider and replaced five minutes before expiry. Init makes no network
// call: ADC is loaded on first use.
package vertex

import (
	"bytes"
	"context"
	_ "embed" // manifest.yaml
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/gemini"
)

const (
	// maxSuccessBody caps a non-streaming success body.
	maxSuccessBody = 32 << 20
	// maxErrorBody caps how much of a non-2xx body is read.
	maxErrorBody = 64 << 10
	// defaultMaxTokens is used for Claude when the request sets no output limit.
	defaultMaxTokens = 4096
	// defaultTokenInfoURL is the Google tokeninfo endpoint.
	defaultTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo" //nolint:gosec // G101: a public endpoint, not a credential
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("vertex: embedded manifest is invalid: %v", err))
	}
	return m
})

func init() { provider.Register(func() provider.Provider { return New() }) }

// Option configures an Adapter before Init. Options exist for tests.
type Option func(*Adapter)

// WithTokenURL replaces the service-account JWT token endpoint.
func WithTokenURL(url string) Option { return func(a *Adapter) { a.tokenURL = url } }

// WithIAMEndpoint replaces the IAM Credentials API host used by impersonation.
func WithIAMEndpoint(url string) Option { return func(a *Adapter) { a.iamBase = url } }

// WithTokenInfoEndpoint replaces the Google tokeninfo endpoint used to resolve
// a user identity in Test connection.
func WithTokenInfoEndpoint(url string) Option { return func(a *Adapter) { a.infoURL = url } }

// WithClock replaces the clock that decides when a cached token is refreshed.
func WithClock(now func() time.Time) Option { return func(a *Adapter) { a.now = now } }

// WithADCLoader replaces google.FindDefaultCredentials, so tests do not depend
// on the host environment.
func WithADCLoader(f func(ctx context.Context, scopes ...string) (*google.Credentials, error)) Option {
	return func(a *Adapter) { a.loadADC = f }
}

// Adapter implements provider.Provider, provider.MessagesNative and
// provider.ConnectionTester for Google Vertex AI. It is immutable after Init
// and safe for concurrent use.
type Adapter struct {
	tokenURL string
	iamBase  string
	infoURL  string
	now      func() time.Time
	loadADC  adcLoader

	base     string
	settings settings
	client   *http.Client
	creds    provider.CredentialPool
	res      *tokenResolver
	log      *slog.Logger
}

var (
	_ provider.Provider         = (*Adapter)(nil)
	_ provider.MessagesNative   = (*Adapter)(nil)
	_ provider.ConnectionTester = (*Adapter)(nil)
)

// New returns an unconfigured Vertex adapter.
func New(opts ...Option) provider.Provider {
	a := &Adapter{now: time.Now, iamBase: defaultIAMBase, infoURL: defaultTokenInfoURL}
	for _, o := range opts {
		o(a)
	}
	if a.loadADC == nil {
		a.loadADC = func(ctx context.Context, scopes ...string) (*google.Credentials, error) {
			return google.FindDefaultCredentials(ctx, scopes...)
		}
	}
	return a
}

// Manifest returns the Vertex manifest.
func (a *Adapter) Manifest() provider.Manifest { return manifest() }

// Init validates cfg and prepares the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	m := manifest()
	mode, ok := m.Mode(cfg.AuthMode)
	if !ok {
		return fmt.Errorf("init: unknown auth mode %q: %w", cfg.AuthMode, provider.ErrInvalidConfig)
	}
	s, err := parseSettings(mode, cfg.Settings)
	if err != nil {
		return err
	}
	baseStr := cfg.BaseURL
	if baseStr == "" {
		baseStr = defaultHost(s.Region)
	}
	base, err := checkBaseURL(baseStr)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: http.DefaultTransport}
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		client = &c
	}
	// Never follow redirects: a bearer token must not reach another host.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default().With("provider", cfg.Slug)
	}
	a.base = base.String()
	for len(a.base) > 0 && a.base[len(a.base)-1] == '/' {
		a.base = a.base[:len(a.base)-1]
	}
	a.settings = s
	a.client = client
	a.creds = creds
	a.log = logger
	a.res = &tokenResolver{
		mode: mode.ID, s: s, client: client, tokenURL: a.tokenURL,
		iamBase: a.iamBase, infoURL: a.infoURL, now: a.now, loadADC: a.loadADC,
	}
	return nil
}

// MapError normalises a non-2xx reply.
func (a *Adapter) MapError(resp *http.Response, body []byte) *gwerr.Error {
	return mapError(resp, body)
}

// ListModels is not supported: publisher model discovery needs permissions that
// vary by project and is part of the admin work (WI-24).
func (a *Adapter) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, provider.ErrNotSupported
}

// pick returns the pool credential for one attempt. Modes without a secret
// field never touch the pool.
func (a *Adapter) pick(ctx context.Context) (provider.Credential, error) {
	if !a.res.needsSecret() {
		return provider.Credential{}, nil
	}
	cred, err := a.creds.Pick(ctx)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return provider.Credential{}, cerr
		}
		return provider.Credential{}, gwerr.Wrap(gwerr.KindAuth, err)
	}
	return cred, nil
}

// report tells the pool how an attempt went. Modes without a pool credential
// have nothing to report.
func (a *Adapter) report(credID string, err error) {
	if credID == "" || !a.res.needsSecret() {
		return
	}
	a.creds.Report(credID, err)
}

// send picks a credential, gets a token, performs the request and maps a
// non-2xx reply. It returns the open 2xx response and the credential id used.
func (a *Adapter) send(ctx context.Context, path string, body []byte, accept string, extra http.Header) (*http.Response, string, error) {
	cred, err := a.pick(ctx)
	if err != nil {
		return nil, "", err
	}
	tok, err := a.res.token(ctx, cred)
	if err != nil {
		return nil, cred.ID, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, cred.ID, gwerr.Wrap(gwerr.KindUpstream, errors.New("build request failed"))
	}
	for k, vs := range extra {
		for _, v := range vs {
			hreq.Header.Add(k, v)
		}
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", accept)
	hreq.Header.Set("User-Agent", "zapway")
	hreq.Header.Set("Authorization", "Bearer "+tok.AccessToken)

	resp, err := a.client.Do(hreq)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cred.ID, cerr // the caller gave up; not a provider failure
		}
		// The *url.Error text holds the URL (with the project id), which is never surfaced.
		return nil, cred.ID, gwerr.Wrap(gwerr.KindRetryable, errors.New("upstream request failed"))
	}
	if resp.StatusCode/100 == 2 {
		return resp, cred.ID, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	mapped := a.MapError(resp, raw)
	if mapped.Kind == gwerr.KindAuth {
		// The token may have been revoked or rotated: refresh it next time.
		a.res.invalidate(cred)
	}
	a.log.Debug("upstream error", "status", resp.StatusCode, "kind", mapped.Kind)
	return nil, cred.ID, mapped
}

// readSuccess reads a non-streaming body up to maxSuccessBody.
func readSuccess(ctx context.Context, r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxSuccessBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, gwerr.FromTransport(err)
	}
	if len(raw) > maxSuccessBody {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("response body exceeds the size limit"))
	}
	return raw, nil
}

// buildCall resolves the publisher of req.Model and builds the body and path.
func (a *Adapter) buildCall(req *canonical.ChatRequest, stream bool) (rt route, path string, body []byte, err error) {
	rt, err = resolveModel(req.Model)
	if err != nil {
		return rt, "", nil, err
	}
	if rt.publisher == publisherAnthropic {
		body, err = claudeBody(req, stream)
		op := "rawPredict"
		if stream {
			op = "streamRawPredict"
		}
		return rt, rt.path(a.settings, op), body, err
	}
	body, err = gemini.BuildRequest(req)
	if stream {
		return rt, rt.path(a.settings, "streamGenerateContent") + "?alt=sse", body, err
	}
	return rt, rt.path(a.settings, "generateContent"), body, err
}

// Chat sends one non-streaming request.
func (a *Adapter) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	rt, path, body, err := a.buildCall(req, false)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, path, body, "application/json", nil)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readSuccess(ctx, resp.Body)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	out, err := decodeChat(rt, raw)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return out, nil
}

// ChatStream opens an SSE stream. It reads the first frame before returning, so
// a status error, or an error as the first frame, is returned here, before any
// byte reaches the client.
func (a *Adapter) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	rt, path, body, err := a.buildCall(req, true)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, path, body, "text/event-stream", nil) //nolint:bodyclose // closed by the stream's Close or by OpenStream on failure
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st, err := openChatStream(rt, resp.Body)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return st, nil
}
