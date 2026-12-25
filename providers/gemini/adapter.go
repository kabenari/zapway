// Package gemini is the native Google Gemini (AI Studio) provider. It speaks
// generateContent and streamGenerateContent and translates the canonical chat
// format to and from them, including function calling, thought signatures,
// structured output and streaming with usage.
//
// Vertex AI Gemini (service-account auth) is a separate provider; this one
// targets generativelanguage.googleapis.com with an API key.
//
// # Translation notes
//
// The API key is sent in the x-goog-api-key header, never in the URL, so it
// cannot leak through proxy logs or *url.Error text.
//
// Gemini correlates function results by name, not by id, so a tool message is
// matched to its function through the tool_call_id of an earlier assistant
// turn. Gemini returns no call ids: the adapter numbers them call_0, call_1, ...
// within each choice. System and developer messages are joined into
// systemInstruction wherever they sit. cache_control and citations on request
// parts are dropped (context caching is a separate resource API).
//
// A thoughtSignature on a non-thought part is kept in a ReasoningBlock (type
// "reasoning", Data) and sent back on the first functionCall of the next
// assistant turn, else on its first text part. Reasoning blocks with text and
// a signature from another provider are sent as thought parts, which Gemini may
// reject; do not mix providers inside one thinking turn.
//
// # Streaming
//
// Frames carry cumulative usageMetadata. A usage event is emitted whenever it
// changes, so a stream that dies mid-way still settles what was reported (D3).
// The last usage event is authoritative. A stream must report a finish reason
// to end cleanly; a body that ends without one is a retryable mid-stream error.
package gemini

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
	"slices"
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
		panic(fmt.Sprintf("gemini: embedded manifest is invalid: %v", err))
	}
	return m
})

func init() { provider.Register(New) }

// Adapter implements provider.Provider for Gemini generateContent. It is
// immutable after Init and safe for concurrent use.
type Adapter struct {
	baseURL  string
	settings settings
	client   *http.Client
	creds    provider.CredentialPool
	log      *slog.Logger
}

var _ provider.Provider = (*Adapter)(nil)

// New returns an unconfigured Gemini adapter. It is a provider.Factory.
func New() provider.Provider { return &Adapter{} }

// Manifest returns the Gemini manifest.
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
	// Never follow redirects: the key must not reach a host the admin did not set.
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
	hreq.Header.Set("x-goog-api-key", cred.Secret.Reveal())

	resp, err := a.client.Do(hreq)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cred.ID, cerr // the caller gave up; not a provider failure
		}
		// The *url.Error text holds the request URL, which carries no secret here.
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

// Chat sends one non-streaming generateContent request.
func (a *Adapter) Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	path, err := buildPath(req.Model, false, a.settings)
	if err != nil {
		return nil, err
	}
	body, err := buildRequest(req)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, http.MethodPost, path, body, "application/json")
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

// ChatStream opens an SSE stream with streamGenerateContent. It reads the
// first frame before returning, so a status error, or an error object as the
// first frame, is returned here, before any byte reaches the client.
func (a *Adapter) ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error) {
	path, err := buildPath(req.Model, true, a.settings)
	if err != nil {
		return nil, err
	}
	body, err := buildRequest(req)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, http.MethodPost, path, body, "text/event-stream") //nolint:bodyclose // closed by eventStream.Close or below
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st := newEventStream(resp.Body)
	if ferr := st.prime(); ferr != nil {
		_ = st.Close()
		if cerr := ctx.Err(); cerr != nil {
			ferr = cerr
		}
		a.report(credID, ferr)
		return nil, ferr
	}
	a.report(credID, nil)
	return st, nil
}

// ListModels calls GET {base}/{api_version}/models, following nextPageToken for
// at most maxModelPages pages and keeping models that support generateContent.
// A server without the endpoint gives provider.ErrNotSupported.
func (a *Adapter) ListModels(ctx context.Context) ([]provider.ModelInfo, error) {
	var out []provider.ModelInfo
	token := ""
	for range maxModelPages {
		path := "/" + a.settings.APIVersion + "/models?pageSize=1000"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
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
			Models []struct {
				Name                       string   `json:"name"`
				DisplayName                string   `json:"displayName"`
				InputTokenLimit            int      `json:"inputTokenLimit"`
				OutputTokenLimit           int      `json:"outputTokenLimit"`
				SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		if len(raw) > maxSuccessBody || json.Unmarshal(raw, &page) != nil {
			return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable models list"))
		}
		a.report(credID, nil)
		for _, m := range page.Models {
			if !supportsGenerate(m.SupportedGenerationMethods) {
				continue
			}
			id := strings.TrimPrefix(m.Name, "models/")
			name := m.DisplayName
			if name == "" {
				name = id
			}
			out = append(out, provider.ModelInfo{ID: id, DisplayName: name, ContextWindow: m.InputTokenLimit, MaxOutputTokens: m.OutputTokenLimit})
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	return out, nil
}

func supportsGenerate(methods []string) bool { return slices.Contains(methods, "generateContent") }
