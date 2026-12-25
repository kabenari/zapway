package azure

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// authFailed is what azidentity returns when Entra ID answers with status. The
// outer wrap carries sensitive text the classifier must not copy.
func authFailed(status int, sensitive string) error {
	afe := &azidentity.AuthenticationFailedError{RawResponse: &http.Response{StatusCode: status}}
	return fmt.Errorf("%s: %w", sensitive, afe)
}

func unavailable() error { return azidentity.NewCredentialUnavailableError("no IMDS here") }

// fakeAAD is a TLS stand-in for the Entra ID authority. It counts token calls.
type fakeAAD struct {
	*httptest.Server
	mu     sync.Mutex
	tokens int
	status int // when non-zero, the token endpoint answers with it
	form   url.Values
}

func newFakeAAD(t *testing.T) *fakeAAD {
	t.Helper()
	f := &fakeAAD{}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/openid-configuration"):
			base := "https://" + r.Host + "/tenant-synthetic"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_endpoint": base + "/oauth2/v2.0/token", "authorization_endpoint": base + "/oauth2/v2.0/authorize",
				"issuer": base + "/v2.0",
			})
		case strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
			_ = r.ParseForm()
			f.mu.Lock()
			f.tokens++
			f.form = r.PostForm
			st := f.status
			f.mu.Unlock()
			if st != 0 {
				w.WriteHeader(st)
				_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"AADSTS7000215 tenant-synthetic detail"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{ //nolint:gosec // G101 false positive: a fixed test marker, not a credential
				"token_type": "Bearer", "access_token": "aad-token-from-fake-authority", "expires_in": 3600, "ext_expires_in": 3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAAD) tokenCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens
}

// fakeAuthorityFactory builds the real azidentity.ClientSecretCredential, but
// points it at the fake authority. It passes the adapter's ClientOptions on
// untouched, so the retry policy the adapter chose is the one under test.
type fakeAuthorityFactory struct {
	aad *fakeAAD
	mu  sync.Mutex
	opt azcore.ClientOptions
}

func (f *fakeAuthorityFactory) ClientSecret(tenantID, clientID, secret string, _ cloud.Configuration, co azcore.ClientOptions) (azcore.TokenCredential, error) {
	f.mu.Lock()
	f.opt = co
	f.mu.Unlock()
	co.Cloud = cloud.Configuration{ActiveDirectoryAuthorityHost: f.aad.URL}
	co.Transport = f.aad.Client()
	return azidentity.NewClientSecretCredential(tenantID, clientID, secret, &azidentity.ClientSecretCredentialOptions{
		ClientOptions: co, DisableInstanceDiscovery: true,
	})
}

func (f *fakeAuthorityFactory) ManagedIdentity(string, azcore.ClientOptions) (azcore.TokenCredential, error) {
	return nil, errors.New("not used")
}

// TestEntraClientSecretAgainstFakeAAD proves the wiring with the real
// azidentity credential: one token fetch serves two upstream calls, the bearer
// reaches Azure OpenAI, and the client secret goes only to the authority.
func TestEntraClientSecretAgainstFakeAAD(t *testing.T) {
	aad := newFakeAAD(t)
	srv := newUpstream(t)
	f := &fakeAuthorityFactory{aad: aad}
	a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: "entra_client_secret", Settings: json.RawMessage(`{"tenant_id":"tenant-synthetic","client_id":"client-synthetic"}`)}, secretPool("c1"))
	for range 2 {
		if _, err := a.Chat(t.Context(), req("m")); err != nil {
			t.Fatalf("Chat: %v", err)
		}
	}
	if n := aad.tokenCalls(); n != 1 {
		t.Errorf("token endpoint called %d times for 2 upstream calls, want 1 (cached)", n)
	}
	for _, r := range srv.all() {
		if got := r.Hdr.Get("Authorization"); got != "Bearer aad-token-from-fake-authority" {
			t.Errorf("upstream Authorization = %q", got)
		}
	}
	aad.mu.Lock()
	defer aad.mu.Unlock()
	if got := aad.form.Get("scope"); !strings.Contains(got, "https://cognitiveservices.azure.com/.default") {
		t.Errorf("token request scope = %q", got)
	}
	if got := aad.form.Get("client_secret"); got != testSecret+"-c1" {
		t.Errorf("authority did not receive the client secret")
	}
}

// TestEntraAzcoreRetriesDisabled proves Retry.MaxRetries = -1 stops the SDK
// retrying a 5xx, so the router alone owns retries (plan Risk 5).
func TestEntraAzcoreRetriesDisabled(t *testing.T) {
	aad := newFakeAAD(t)
	aad.status = http.StatusServiceUnavailable
	srv := newUpstream(t)
	f := &fakeAuthorityFactory{aad: aad}
	a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: "entra_client_secret", Settings: json.RawMessage(`{"tenant_id":"tenant-synthetic","client_id":"client-synthetic"}`)}, secretPool("c1"))
	_, err := a.Chat(t.Context(), req("m"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) {
		t.Fatalf("err = %v, want *gwerr.Error", err)
	}
	if ge.Kind != gwerr.KindRetryable || ge.Code != "entra_unreachable" {
		t.Errorf("kind=%q code=%q, want retryable entra_unreachable", ge.Kind, ge.Code)
	}
	if strings.Contains(ge.Message, "tenant-synthetic") || strings.Contains(ge.Message, "AADSTS") {
		t.Errorf("message leaks AAD detail: %q", ge.Message)
	}
	if n := aad.tokenCalls(); n != 1 {
		t.Errorf("token endpoint called %d times for one failing attempt, want 1 (no SDK retry)", n)
	}
	if f.opt.Retry.MaxRetries != -1 {
		t.Errorf("ClientOptions.Retry.MaxRetries = %d, want -1", f.opt.Retry.MaxRetries)
	}
	if n := len(srv.all()); n != 0 {
		t.Errorf("upstream saw %d requests after a token failure", n)
	}
}

// TestEntraAuthFailedAgainstFakeAAD checks a rejected secret end to end.
func TestEntraAuthFailedAgainstFakeAAD(t *testing.T) {
	aad := newFakeAAD(t)
	aad.status = http.StatusUnauthorized
	srv := newUpstream(t)
	a := build(t, openaiSpec(t), &fakeAuthorityFactory{aad: aad}, provider.Config{BaseURL: srv.URL, AuthMode: "entra_client_secret", Settings: json.RawMessage(`{"tenant_id":"tenant-synthetic","client_id":"client-synthetic"}`)}, secretPool("c1"))
	_, err := a.Chat(t.Context(), req("m"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindAuth || ge.Code != "entra_auth_failed" {
		t.Fatalf("err = %v, want auth entra_auth_failed", err)
	}
}
