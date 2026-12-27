package provider

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
)

// Sentinel errors.
var (
	// ErrNotSupported is returned by operations a provider does not implement.
	ErrNotSupported = errors.New("provider: operation not supported")
	// ErrNoCredentials is returned by CredentialPool.Pick when no credential is usable.
	ErrNoCredentials = errors.New("provider: no usable credential")
	// ErrInvalidConfig is wrapped by Init with the reason a Config was rejected.
	ErrInvalidConfig = errors.New("provider: invalid config")
	// ErrUnknownProvider is returned by Registry.New for an unregistered type.
	ErrUnknownProvider = errors.New("provider: unknown provider type")
)

// Provider is one configured upstream connection. The registry hands out a
// fresh, unconfigured instance per New call; the host calls Init once. After
// Init returns, every method must be safe for concurrent use.
type Provider interface {
	// Manifest describes the provider type.
	Manifest() Manifest
	// Init configures the instance. It must not make network calls: the
	// snapshot builder stays fast and offline. Errors wrap ErrInvalidConfig.
	Init(cfg Config, creds CredentialPool) error
	// ListModels discovers upstream models. Providers without discovery
	// return ErrNotSupported.
	ListModels(ctx context.Context) ([]ModelInfo, error)

	// Chat sends one non-streaming request. Errors are *gwerr.Error (or wrap
	// one). On success it must return a nil error interface, never a nil
	// *gwerr.Error converted to error. It must not mutate req: the router
	// shares req across fallback attempts.
	Chat(ctx context.Context, req *canonical.ChatRequest) (*canonical.ChatResponse, error)
	// ChatStream opens a stream. Every failure knowable from the response
	// status and headers is returned here, before any event exists, because
	// fallback and retry are only allowed before the first byte reaches the
	// client. Errors that arrive after the first event are mid-stream: they
	// come from Stream.Next as *gwerr.Error and are never retried. The
	// adapter must request usage from upstream so stream settlement works.
	ChatStream(ctx context.Context, req *canonical.ChatRequest) (canonical.Stream, error)

	// MapError normalises a non-2xx upstream reply. resp is the response
	// whose body was already read into body; resp.Body is not read again.
	// Providers without a custom error shape return
	// gwerr.FromStatus(resp.StatusCode, resp.Header, "", "").
	MapError(resp *http.Response, body []byte) *gwerr.Error
}

// Config is what the host knows about one provider row. It holds no secrets.
type Config struct {
	ProviderID string          // store id, for logs and metric labels only
	Slug       string          // provider slug, for example "azure-prod"
	BaseURL    string          // admin-set; adapters never accept a caller-supplied host (SSRF rule)
	AuthMode   string          // manifest AuthMode.ID; "" means the manifest's first mode
	Settings   json.RawMessage // non-secret manifest fields (region, api_version, ...)
	HTTPClient *http.Client    // tuned client from the host; nil means the adapter builds a default
	Logger     *slog.Logger    // nil means slog.Default(); adapters never log bodies or headers
}

// Credential is one decrypted upstream credential. Secret redacts itself in
// every formatter.
type Credential struct {
	ID, Label string
	Secret    secrets.Secret
	Weight    int
}

// CredentialPool hands the adapter a credential per upstream attempt.
type CredentialPool interface {
	// Pick returns the credential for one attempt, or ErrNoCredentials when
	// none is usable.
	Pick(ctx context.Context) (Credential, error)
	// Report records the outcome of an attempt (a nil error means success) so
	// the pool can cool a credential down on gwerr.KindQuota or KindAuth. The
	// adapter calls it when Chat returns, and when ChatStream returns (opened
	// or failed). Mid-stream errors are not reported here.
	Report(credentialID string, err error)
}

type staticPool struct {
	creds []Credential
	next  atomic.Uint64
}

// StaticPool returns a pool that rotates through creds in order and never
// cools down. It is for tests, the conformance harness and single-credential
// setups.
func StaticPool(creds ...Credential) CredentialPool {
	return &staticPool{creds: append([]Credential(nil), creds...)}
}

func (p *staticPool) Pick(ctx context.Context) (Credential, error) {
	if err := ctx.Err(); err != nil {
		return Credential{}, err
	}
	if len(p.creds) == 0 {
		return Credential{}, ErrNoCredentials
	}
	i := (p.next.Add(1) - 1) % uint64(len(p.creds))
	return p.creds[i], nil
}

func (*staticPool) Report(string, error) {}

// ModelInfo describes one upstream model returned by ListModels.
type ModelInfo struct {
	ID              string       // upstream model or deployment id
	DisplayName     string       // human name; may equal ID
	ContextWindow   int          // 0 when unknown
	MaxOutputTokens int          // 0 when unknown
	Capabilities    []Capability // subset of the manifest's capabilities
	// Deprecated is set when the provider marks the model as on its way out.
	Deprecated bool
	// ShutdownAt is when the provider says the model stops; zero if it does not say.
	ShutdownAt time.Time
}
