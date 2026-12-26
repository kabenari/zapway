package azure

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// Auth mode ids shared by both Azure manifests.
const (
	modeAPIKey          = "api_key"
	modeEntraSecret     = "entra_client_secret" //nolint:gosec // G101 false positive: an auth mode id, not a credential
	modeEntraManagedIdn = "entra_managed_identity"
)

// TokenCredentialFactory builds the azidentity credentials. The default builds
// the real ones; tests inject fakes.
type TokenCredentialFactory interface {
	// ClientSecret builds a client-secret credential for one tenant and app.
	ClientSecret(tenantID, clientID, secret string, c cloud.Configuration, co azcore.ClientOptions) (azcore.TokenCredential, error)
	// ManagedIdentity builds a managed-identity credential. An empty clientID
	// means the system-assigned identity.
	ManagedIdentity(clientID string, co azcore.ClientOptions) (azcore.TokenCredential, error)
}

type azidentityFactory struct{}

func (azidentityFactory) ClientSecret(tenantID, clientID, secret string, c cloud.Configuration, co azcore.ClientOptions) (azcore.TokenCredential, error) {
	co.Cloud = c
	return azidentity.NewClientSecretCredential(tenantID, clientID, secret, &azidentity.ClientSecretCredentialOptions{ClientOptions: co})
}

func (azidentityFactory) ManagedIdentity(clientID string, co azcore.ClientOptions) (azcore.TokenCredential, error) {
	opts := &azidentity.ManagedIdentityCredentialOptions{ClientOptions: co}
	if clientID != "" {
		opts.ID = azidentity.ClientID(clientID)
	}
	return azidentity.NewManagedIdentityCredential(opts)
}

// authorizer sets the auth headers of one upstream attempt.
type authorizer struct {
	mode     string
	keyHdr   string // keyHeaderAPIKey or keyHeaderBearer, api_key mode only
	scope    string
	factory  TokenCredentialFactory
	tenantID string
	clientID string
	cloudCfg cloud.Configuration
	opts     azcore.ClientOptions

	mi azcore.TokenCredential // managed identity, built at Init

	mu    sync.Mutex
	creds map[string]azcore.TokenCredential // client secret, by pool credential id
}

// newAuthorizer builds the authorizer for mode. It makes no network call.
func newAuthorizer(mode string, s settings, f TokenCredentialFactory, httpClient *http.Client) (*authorizer, error) {
	ci := clouds[s.Cloud]
	co := azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: -1}} // the router owns retries
	// Managed identity talks to the platform's own link-local endpoint, which
	// the host's guarded client refuses. No user-set URL is involved.
	if httpClient != nil && mode != modeEntraManagedIdn {
		co.Transport = httpClient
	}
	a := &authorizer{
		mode: mode, keyHdr: s.KeyHeader, scope: ci.Scope, factory: f,
		tenantID: s.TenantID, clientID: s.ClientID, cloudCfg: ci.Config, opts: co,
		creds: map[string]azcore.TokenCredential{},
	}
	if mode == modeEntraManagedIdn {
		mi, err := f.ManagedIdentity(s.ClientID, co)
		if err != nil {
			return nil, fmt.Errorf("init: managed identity credential: %w", provider.ErrInvalidConfig)
		}
		a.mi = mi
	}
	return a, nil
}

// authorize is the openaicompat.Options.Authorize hook.
func (a *authorizer) authorize(ctx context.Context, h http.Header, cred provider.Credential) error {
	switch a.mode {
	case modeAPIKey:
		if a.keyHdr == keyHeaderBearer {
			h.Set("Authorization", "Bearer "+cred.Secret.Reveal())
		} else {
			h.Set("api-key", cred.Secret.Reveal())
		}
		return nil
	case modeEntraSecret:
		tc, err := a.clientSecretCredential(cred)
		if err != nil {
			return err
		}
		return a.setBearer(ctx, h, tc)
	case modeEntraManagedIdn:
		return a.setBearer(ctx, h, a.mi)
	}
	return gwerr.New(gwerr.KindAuth, 0, "unknown_auth_mode", "unknown auth mode")
}

func (a *authorizer) clientSecretCredential(cred provider.Credential) (azcore.TokenCredential, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if tc, ok := a.creds[cred.ID]; ok {
		return tc, nil
	}
	tc, err := a.factory.ClientSecret(a.tenantID, a.clientID, cred.Secret.Reveal(), a.cloudCfg, a.opts)
	if err != nil {
		return nil, gwerr.New(gwerr.KindAuth, 0, "entra_invalid_credential", "could not build the Entra ID credential")
	}
	a.creds[cred.ID] = tc
	return tc, nil
}

func (a *authorizer) setBearer(ctx context.Context, h http.Header, tc azcore.TokenCredential) error {
	tok, err := tc.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{a.scope}})
	if err != nil {
		return classifyTokenError(ctx, err)
	}
	h.Set("Authorization", "Bearer "+tok.Token)
	return nil
}

// unavailableType is the concrete type azidentity uses for "no managed
// identity endpoint here". It is unexported, so it is recognised through the
// SDK's own constructor.
var unavailableType = reflect.TypeOf(azidentity.NewCredentialUnavailableError(""))

func isUnavailable(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if reflect.TypeOf(err) == unavailableType {
			return true
		}
	}
	return false
}

// classifyTokenError maps a token fetch failure to a gwerr. The messages are
// fixed: no AAD response text, tenant id or client id is copied in, and the
// cause is attached only as the unlogged Err.
func classifyTokenError(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var failed *azidentity.AuthenticationFailedError
	if errors.As(err, &failed) && failed.RawResponse != nil {
		switch st := failed.RawResponse.StatusCode; {
		case st == http.StatusBadRequest, st == http.StatusUnauthorized, st == http.StatusForbidden:
			return withCause(gwerr.New(gwerr.KindAuth, 0, "entra_auth_failed", "Entra ID rejected the credential"), err)
		case st == http.StatusTooManyRequests:
			return withCause(gwerr.New(gwerr.KindQuota, 0, "entra_throttled", "Entra ID throttled the token request"), err)
		case st >= 500:
			return withCause(gwerr.New(gwerr.KindRetryable, 0, "entra_unreachable", "Entra ID is unavailable"), err)
		}
	}
	if isUnavailable(err) {
		return withCause(gwerr.New(gwerr.KindAuth, 0, "entra_unavailable", "no managed identity endpoint is available"), err)
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return withCause(gwerr.New(gwerr.KindRetryable, 0, "entra_unreachable", "Entra ID is unreachable"), err)
	}
	return withCause(gwerr.New(gwerr.KindUpstream, 0, "entra_error", "token request failed"), err)
}

func withCause(e *gwerr.Error, cause error) *gwerr.Error {
	e.Err = cause
	return e
}
