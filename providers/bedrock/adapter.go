// Package bedrock is the native AWS Bedrock provider. Chat and streaming go
// through the Converse API (POST /model/{id}/converse and converse-stream),
// which serves every Bedrock model. Anthropic Messages bodies go through
// InvokeModel for Claude models: the adapter implements provider.MessagesNative
// (routing to it is WI-31).
//
// # Authentication
//
// Three modes, each a manifest variant: access_key (one JSON credential value
// {"access_key_id","secret_access_key","session_token"?}), iam_role (the SDK
// default credential chain: environment, shared config, web identity, ECS, Pod
// Identity, EC2 instance profile) and assume_role (STS AssumeRole from the
// default chain, refreshed five minutes before expiry). Every request is signed
// with SigV4 using the SDK signer. Credentials for the two ambient modes are
// resolved lazily, so Init makes no network call and does no I/O.
//
// # Test connection
//
// *Adapter implements provider.ConnectionTester: it resolves the credentials
// and calls STS GetCallerIdentity, which needs no IAM permission, and reports
// the caller ARN.
//
// # Translation notes
//
// System and developer messages are hoisted into the top-level system field.
// Dropped on the request: seed, presence_penalty, frequency_penalty, user, tool
// "strict" and citations. n greater than 1 and response_format are rejected
// with bad_request, as is reasoning on a non-Anthropic model id and an http(s)
// image URL (Converse takes bytes, not URLs). Reasoning effort maps to a
// thinking budget of 2048 (low), 8192 (medium) or 16384 (high) tokens when no
// budget_tokens is given. A tool result with no text is sent as "(empty)",
// because Converse rejects an empty tool result. Unsigned thinking blocks are
// dropped, because Anthropic models reject them. Extra["additionalModelRequestFields"]
// is passed through; all other Extra keys are ignored.
//
// Converse reports inputTokens without cache reads and writes, so the adapter
// folds them into the prompt count (see usage.go). Thinking tokens are not
// reported separately, so Usage.ReasoningTokens is always 0.
package bedrock

import (
	"bytes"
	"context"
	_ "embed" // manifest.yaml
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	// maxSuccessBody caps a non-streaming success body.
	maxSuccessBody = 32 << 20
	// maxErrorBody caps how much of a non-2xx body is read.
	maxErrorBody = 64 << 10
	// signingService is the SigV4 service name of bedrock-runtime.
	signingService = "bedrock"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("bedrock: embedded manifest is invalid: %v", err))
	}
	return m
})

func init() { provider.Register(func() provider.Provider { return New() }) }

// Option configures an Adapter before Init. Options exist for tests.
type Option func(*Adapter)

// WithSTSEndpoint sends STS calls (AssumeRole, GetCallerIdentity) to url
// instead of the regional AWS endpoint.
func WithSTSEndpoint(url string) Option { return func(a *Adapter) { a.stsEndpoint = url } }

// WithConfigOptions adds options to the SDK default-config load used by the
// iam_role and assume_role modes.
func WithConfigOptions(opts ...config.LoadOptionsFunc) Option {
	return func(a *Adapter) {
		for _, o := range opts {
			a.loadOpts = append(a.loadOpts, o)
		}
	}
}

// WithClock replaces the signing clock.
func WithClock(now func() time.Time) Option { return func(a *Adapter) { a.now = now } }

// Adapter implements provider.Provider, provider.MessagesNative and
// provider.ConnectionTester for AWS Bedrock. It is immutable after Init and
// safe for concurrent use.
type Adapter struct {
	stsEndpoint string
	loadOpts    []func(*config.LoadOptions) error
	now         func() time.Time

	base     *url.URL
	settings settings
	client   *http.Client
	creds    provider.CredentialPool
	res      *credResolver
	signer   *v4.Signer
	log      *slog.Logger
}

var (
	_ provider.Provider          = (*Adapter)(nil)
	_ provider.MessagesNative    = (*Adapter)(nil)
	_ provider.NativeModelFilter = (*Adapter)(nil)
	_ provider.ConnectionTester  = (*Adapter)(nil)
)

// New returns an unconfigured Bedrock adapter.
func New(opts ...Option) provider.Provider {
	a := &Adapter{now: time.Now}
	for _, o := range opts {
		o(a)
	}
	return a
}

// SupportsNativeModel reports whether model takes an Anthropic Messages body:
// Bedrock Claude ids and inference-profile ids name their vendor. An
// application inference profile ARN does not, so it is translated.
func (a *Adapter) SupportsNativeModel(model string) bool {
	return strings.Contains(model, "anthropic.")
}

// Manifest returns the Bedrock manifest.
func (a *Adapter) Manifest() provider.Manifest { return manifest() }

// runtimeHost returns the default bedrock-runtime host for a region.
func runtimeHost(region string) string {
	suffix := "amazonaws.com"
	if strings.HasPrefix(region, "cn-") {
		suffix = "amazonaws.com.cn"
	}
	return "https://bedrock-runtime." + region + "." + suffix
}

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
		baseStr = runtimeHost(s.Region)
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
	// Never follow redirects: a signed request must not reach another host.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default().With("provider", cfg.Slug)
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.base = base
	a.settings = s
	a.client = client
	a.creds = creds
	a.log = logger
	a.signer = v4.NewSigner()
	a.res = newCredResolver(mode.ID, s, client, a.stsEndpoint, a.loadOpts)
	return nil
}

// MapError normalises a non-2xx reply.
func (a *Adapter) MapError(resp *http.Response, body []byte) *gwerr.Error {
	return mapError(resp, body)
}

// ListModels is not supported: discovery needs the control-plane endpoint and
// is part of the admin work (WI-24).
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

// modelPath returns the request path for a model id and operation. The id is
// escaped once, with ":" written as %3A like the AWS SDKs do, and the signer
// signs exactly the path that is sent.
func (a *Adapter) modelURL(model, op string) *url.URL {
	prefix := strings.TrimRight(a.base.Path, "/")
	esc := strings.ReplaceAll(url.PathEscape(model), ":", "%3A")
	u := *a.base
	u.Path = prefix + "/model/" + model + "/" + op
	u.RawPath = strings.TrimRight(a.base.EscapedPath(), "/") + "/model/" + esc + "/" + op
	return &u
}

// sendRaw signs and sends one POST. header holds extra request headers.
// It returns the open 2xx response, or a mapped error. The credential id is
// returned for pool reporting ("" when the mode has no pool credential).
func (a *Adapter) sendRaw(ctx context.Context, model, op string, body []byte, accept string, header http.Header) (*http.Response, string, error) {
	cred, err := a.pick(ctx)
	if err != nil {
		return nil, "", err
	}
	awsCreds, _, err := a.res.retrieve(ctx, cred)
	if err != nil {
		return nil, cred.ID, err
	}
	u := a.modelURL(model, op)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, cred.ID, gwerr.Wrap(gwerr.KindUpstream, errors.New("build request failed"))
	}
	for k, vs := range header {
		for _, v := range vs {
			hreq.Header.Add(k, v)
		}
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", accept)
	hreq.Header.Set("User-Agent", "zapway")
	if err := a.sign(ctx, hreq, awsCreds, body); err != nil {
		return nil, cred.ID, err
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

// sign applies SigV4 to req.
func (a *Adapter) sign(ctx context.Context, req *http.Request, c aws.Credentials, body []byte) error {
	if err := signRequest(ctx, a.signer, req, c, body, a.settings.Region, a.now()); err != nil {
		return gwerr.Wrap(gwerr.KindUpstream, errors.New("sign request failed"))
	}
	return nil
}

// Chat sends one non-streaming Converse request.
func (a *Adapter) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	body, err := buildConverse(req)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.sendRaw(ctx, req.Model, "converse", body, "application/json", nil)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readSuccessBody(ctx, resp.Body)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	out, err := decodeConverse(raw, resp.Header.Get("x-amzn-requestid"), req.Model)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return out, nil
}

// readSuccessBody reads a capped 2xx body, classifying failures.
func readSuccessBody(ctx context.Context, r io.Reader) ([]byte, error) {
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

// ChatStream opens a ConverseStream. It reads the first frame before returning,
// so a status error, or an exception as the first frame, is returned here,
// before any byte reaches the client.
func (a *Adapter) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	body, err := buildConverse(req)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.sendRaw(ctx, req.Model, "converse-stream", body, "application/vnd.amazon.eventstream", nil) //nolint:bodyclose // closed by converseStream.Close or below
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st := newConverseStream(resp.Body, resp.Header.Get("x-amzn-requestid"), req.Model)
	if perr := st.prime(); perr != nil {
		_ = st.Close()
		if cerr := ctx.Err(); cerr != nil {
			perr = cerr
		}
		a.report(credID, perr)
		return nil, perr
	}
	a.report(credID, nil)
	return st, nil
}
