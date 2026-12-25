package azure

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/azure/azuretest"
)

const (
	testKey    = "unit-test-api-key-value"
	testSecret = "unit-test-client-secret-xx"
	okBody     = `{"id":"x","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`
	sseOK      = "data: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
)

// loadManifest reads the real manifest of an Azure provider folder, so these
// tests exercise what ships.
func loadManifest(t *testing.T, dir string) provider.Manifest {
	t.Helper()
	b, err := os.ReadFile("../../" + dir + "/manifest.yaml") //nolint:gosec // G304: dir is a literal from this test file, never input
	if err != nil {
		t.Fatal(err)
	}
	m, err := provider.ParseManifest(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The specs mirror providers/azureopenai and providers/azurefoundry. Their
// conformance fixtures assert the exact path, which keeps the copies honest.
func openaiSpec(t *testing.T) Spec {
	return Spec{
		Manifest: loadManifest(t, "azureopenai"),
		ChatPath: func(model, v string) string {
			p := "/openai/deployments/" + model + "/chat/completions"
			if v != "" {
				p += "?api-version=" + url.QueryEscape(v)
			}
			return p
		},
		DefaultAPIVersion: "2024-10-21", DefaultKeyHeader: "api-key",
	}
}

func foundrySpec(t *testing.T) Spec {
	return Spec{
		Manifest: loadManifest(t, "azurefoundry"),
		ChatPath: func(_, v string) string {
			p := "/chat/completions"
			if v != "" {
				p += "?api-version=" + url.QueryEscape(v)
			}
			return p
		},
		DefaultAPIVersion: "2024-05-01-preview", DefaultKeyHeader: "api-key", AllowBasePath: true,
	}
}

// seen is one request the fake upstream received.
type seen struct {
	URI  string
	Hdr  http.Header
	Body string
}

type upstream struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []seen
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.reqs = append(u.reqs, seen{URI: r.URL.RequestURI(), Hdr: r.Header.Clone(), Body: string(b)})
		u.mu.Unlock()
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseOK))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(okBody))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) all() []seen {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]seen(nil), u.reqs...)
}

func (u *upstream) last(t *testing.T) seen {
	t.Helper()
	r := u.all()
	if len(r) == 0 {
		t.Fatal("upstream saw no request")
	}
	return r[len(r)-1]
}

func keyPool() provider.CredentialPool {
	return provider.StaticPool(provider.Credential{ID: "k1", Secret: secrets.NewSecret(testKey)})
}

func secretPool(ids ...string) provider.CredentialPool {
	var cs []provider.Credential
	for _, id := range ids {
		cs = append(cs, provider.Credential{ID: id, Secret: secrets.NewSecret(testSecret + "-" + id)})
	}
	return provider.StaticPool(cs...)
}

func req(model string) *canonical.ChatRequest {
	return &canonical.ChatRequest{Model: model, Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("hi")}}}
}

// build returns an initialised adapter.
func build(t *testing.T, s Spec, f TokenCredentialFactory, cfg provider.Config, p provider.CredentialPool) *Adapter {
	t.Helper()
	var opts []Option
	if f != nil {
		opts = append(opts, WithTokenCredentials(f))
	}
	a := New(s, opts...)
	if err := a.Init(cfg, p); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return a
}

const entraSettings = `{"tenant_id":"tenant-synthetic","client_id":"client-synthetic"}`

func TestInitRejects(t *testing.T) {
	tests := []struct {
		name string
		spec func(*testing.T) Spec
		cfg  provider.Config
	}{
		{"unknown auth mode", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "nope"}},
		{"unknown setting", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "api_key", Settings: json.RawMessage(`{"surprise":"x"}`)}},
		{"api_version wrong type", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "api_key", Settings: json.RawMessage(`{"api_version":5}`)}},
		{"client_secret mode without tenant_id", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "entra_client_secret", Settings: json.RawMessage(`{"client_id":"c"}`)}},
		{"client_secret mode without client_id", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "entra_client_secret", Settings: json.RawMessage(`{"tenant_id":"t"}`)}},
		{"unknown cloud", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "entra_managed_identity", Settings: json.RawMessage(`{"cloud":"mars"}`)}},
		{"http to a non-loopback host", openaiSpec, provider.Config{BaseURL: "http://r.openai.azure.com", AuthMode: "api_key"}},
		{"azure-openai base URL with a path", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com/openai", AuthMode: "api_key"}},
		{"missing base URL", openaiSpec, provider.Config{AuthMode: "api_key"}},
		{"key_header on azure-openai", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "api_key", Settings: json.RawMessage(`{"key_header":"bearer"}`)}},
		{"key_header outside its options", foundrySpec, provider.Config{BaseURL: "https://r.services.ai.azure.com/models", AuthMode: "api_key", Settings: json.RawMessage(`{"key_header":"cookie"}`)}},
		{"secret field smuggled as a setting", openaiSpec, provider.Config{BaseURL: "https://r.openai.azure.com", AuthMode: "entra_client_secret", Settings: json.RawMessage(`{"tenant_id":"t","client_id":"c","client_secret":"s"}`)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := New(tc.spec(t), WithTokenCredentials(&azuretest.Factory{}))
			err := a.Init(tc.cfg, secretPool("c1"))
			if !errors.Is(err, provider.ErrInvalidConfig) {
				t.Fatalf("Init error = %v, want ErrInvalidConfig", err)
			}
			if strings.Contains(err.Error(), testSecret) {
				t.Errorf("error leaks a secret: %v", err)
			}
		})
	}
}

// noNetwork fails the test on any use.
type noNetwork struct{ t *testing.T }

func (n noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("unexpected network call to %s", r.URL.Redacted())
	return nil, errors.New("no network in this test")
}

func TestInitMakesNoNetworkCall(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  provider.Config
		pool provider.CredentialPool
	}{
		{"api_key", provider.Config{AuthMode: "api_key"}, keyPool()},
		{"entra_client_secret", provider.Config{AuthMode: "entra_client_secret", Settings: json.RawMessage(entraSettings)}, secretPool("c1")},
		{"entra_managed_identity", provider.Config{AuthMode: "entra_managed_identity"}, provider.StaticPool()},
	} {
		for _, real := range []bool{false, true} {
			name := tc.name + "/fake"
			var f TokenCredentialFactory = &azuretest.Factory{}
			if real {
				name, f = tc.name+"/azidentity", nil
			}
			t.Run(name, func(t *testing.T) {
				cfg := tc.cfg
				cfg.BaseURL = "https://r.openai.azure.com"
				cfg.HTTPClient = &http.Client{Transport: noNetwork{t}}
				build(t, openaiSpec(t), f, cfg, tc.pool)
			})
		}
	}
}

func TestChatPath(t *testing.T) {
	tests := []struct {
		name     string
		spec     func(*testing.T) Spec
		base     string // appended to the server URL
		settings string
		model    string
		want     string
	}{
		{"azure-openai deployments path", openaiSpec, "", "", "gpt-5", "/openai/deployments/gpt-5/chat/completions?api-version=2024-10-21"},
		{"azure-openai custom version", openaiSpec, "", `{"api_version":"2025-01-01-preview"}`, "gpt-5", "/openai/deployments/gpt-5/chat/completions?api-version=2025-01-01-preview"},
		{"azure-openai empty version omits the query", openaiSpec, "", `{"api_version":""}`, "gpt-5", "/openai/deployments/gpt-5/chat/completions"},
		{"deployment with a space stays one segment", openaiSpec, "", "", "my dep", "/openai/deployments/my%20dep/chat/completions?api-version=2024-10-21"},
		{"deployment with a slash stays one segment", openaiSpec, "", "", "a/b", "/openai/deployments/a%2Fb/chat/completions?api-version=2024-10-21"},
		{"foundry default", foundrySpec, "", "", "m", "/chat/completions?api-version=2024-05-01-preview"},
		{"foundry base path prefix", foundrySpec, "/models", "", "m", "/models/chat/completions?api-version=2024-05-01-preview"},
		{"foundry empty version omits the query", foundrySpec, "/models", `{"api_version":""}`, "m", "/models/chat/completions"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newUpstream(t)
			cfg := provider.Config{BaseURL: srv.URL + tc.base, AuthMode: "api_key"}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			a := build(t, tc.spec(t), nil, cfg, keyPool())
			if _, err := a.Chat(t.Context(), req(tc.model)); err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if got := srv.last(t).URI; got != tc.want {
				t.Errorf("Chat URI = %q, want %q", got, tc.want)
			}
			st, err := a.ChatStream(t.Context(), req(tc.model))
			if err != nil {
				t.Fatalf("ChatStream: %v", err)
			}
			_ = st.Close()
			if got := srv.last(t).URI; got != tc.want {
				t.Errorf("ChatStream URI = %q, want %q", got, tc.want)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(srv.last(t).Body), &body); err != nil || body["model"] != tc.model {
				t.Errorf("body model = %v (err %v), want %q kept in the body", body["model"], err, tc.model)
			}
		})
	}
}

func TestAPIKeyHeader(t *testing.T) {
	tests := []struct {
		name      string
		spec      func(*testing.T) Spec
		base      string
		settings  string
		wantKey   string
		wantBeare string
	}{
		{"azure-openai api-key", openaiSpec, "", "", testKey, ""},
		{"foundry default api-key", foundrySpec, "/models", "", testKey, ""},
		{"foundry explicit api-key", foundrySpec, "/models", `{"key_header":"api-key"}`, testKey, ""},
		{"foundry bearer", foundrySpec, "/models", `{"key_header":"bearer"}`, "", "Bearer " + testKey},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newUpstream(t)
			cfg := provider.Config{BaseURL: srv.URL + tc.base, AuthMode: "api_key"}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			a := build(t, tc.spec(t), nil, cfg, keyPool())
			if _, err := a.Chat(t.Context(), req("m")); err != nil {
				t.Fatalf("Chat: %v", err)
			}
			h := srv.last(t).Hdr
			if got := h.Get("api-key"); got != tc.wantKey {
				t.Errorf("api-key = %q, want %q", got, tc.wantKey)
			}
			if got := h.Get("Authorization"); got != tc.wantBeare {
				t.Errorf("Authorization = %q, want %q", got, tc.wantBeare)
			}
		})
	}
}

func TestEntraBearerHeader(t *testing.T) {
	scopes := map[string]string{
		"public": "https://cognitiveservices.azure.com/.default",
		"usgov":  "https://cognitiveservices.azure.us/.default",
		"china":  "https://cognitiveservices.azure.cn/.default",
	}
	authority := map[string]string{
		"public": "https://login.microsoftonline.com/",
		"usgov":  "https://login.microsoftonline.us/",
		"china":  "https://login.chinacloudapi.cn/",
	}
	for cloudName, wantScope := range scopes {
		for _, mode := range []string{"entra_client_secret", "entra_managed_identity"} {
			t.Run(cloudName+"/"+mode, func(t *testing.T) {
				srv := newUpstream(t)
				f := &azuretest.Factory{Token: "aad-token-synthetic"} //nolint:gosec // G101 false positive: a fixed test marker, not a credential
				settings := `{"cloud":"` + cloudName + `"}`
				p := provider.StaticPool()
				if mode == "entra_client_secret" {
					settings = `{"cloud":"` + cloudName + `","tenant_id":"t","client_id":"c"}`
					p = secretPool("c1")
				}
				a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: mode, Settings: json.RawMessage(settings)}, p)
				if _, err := a.Chat(t.Context(), req("m")); err != nil {
					t.Fatalf("Chat: %v", err)
				}
				h := srv.last(t).Hdr
				if got := h.Get("Authorization"); got != "Bearer aad-token-synthetic" {
					t.Errorf("Authorization = %q", got)
				}
				if h.Get("api-key") != "" {
					t.Error("api-key must not be sent in an Entra mode")
				}
				var got [][]string
				if mode == "entra_client_secret" {
					builds := f.SecretBuilds()
					if len(builds) != 1 || builds[0].AuthorityHost != authority[cloudName] {
						t.Fatalf("secret builds = %+v, want one against %s", builds, authority[cloudName])
					}
					got = builds[0].Cred.Scopes()
				} else {
					got = f.ManagedCredentials()[0].Scopes()
				}
				if !reflect.DeepEqual(got, [][]string{{wantScope}}) {
					t.Errorf("scopes = %v, want [[%s]]", got, wantScope)
				}
			})
		}
	}
}

func TestEntraClientSecretNeverSentUpstream(t *testing.T) {
	srv := newUpstream(t)
	f := &azuretest.Factory{Token: "aad-token-realistic.differs.from-secret"}
	a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: "entra_client_secret", Settings: json.RawMessage(entraSettings)}, secretPool("c1"))
	if _, err := a.Chat(t.Context(), req("m")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	st, err := a.ChatStream(t.Context(), req("m"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	_ = st.Close()
	secret := testSecret + "-c1"
	if b := f.SecretBuilds(); len(b) != 1 || b[0].Secret != secret {
		t.Fatalf("factory got %+v, want the pool secret", b)
	}
	for _, r := range srv.all() {
		if strings.Contains(r.URI, secret) || strings.Contains(r.Body, secret) {
			t.Errorf("client secret in URL or body: %s", r.URI)
		}
		for k, vs := range r.Hdr {
			for _, v := range vs {
				if strings.Contains(v, secret) || strings.Contains(k, secret) {
					t.Errorf("client secret in header %s", k)
				}
			}
		}
	}
}

func TestEntraCredentialBuiltOncePerPoolCredential(t *testing.T) {
	srv := newUpstream(t)
	f := &azuretest.Factory{}
	// the static pool round-robins c1, c2, c1, c2
	a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: "entra_client_secret", Settings: json.RawMessage(entraSettings)}, secretPool("c1", "c2"))
	for range 4 {
		if _, err := a.Chat(t.Context(), req("m")); err != nil {
			t.Fatalf("Chat: %v", err)
		}
	}
	builds := f.SecretBuilds()
	if len(builds) != 2 {
		t.Fatalf("built %d credentials, want 2 (one per pool credential)", len(builds))
	}
	if builds[0].Secret == builds[1].Secret {
		t.Error("the two credentials were built from the same secret")
	}
	for i, b := range builds {
		if n := len(b.Cred.Scopes()); n != 2 {
			t.Errorf("credential %d: GetToken called %d times, want 2 (once per attempt, reused)", i, n)
		}
	}
}

func TestEntraManagedIdentityClientIDOptional(t *testing.T) {
	for _, tc := range []struct{ name, settings, want string }{
		{"system-assigned", `{}`, ""},
		{"system-assigned, no settings", ``, ""},
		{"user-assigned", `{"client_id":"uami-synthetic"}`, "uami-synthetic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newUpstream(t)
			f := &azuretest.Factory{}
			cfg := provider.Config{BaseURL: srv.URL, AuthMode: "entra_managed_identity"}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			a := build(t, openaiSpec(t), f, cfg, provider.StaticPool())
			if got := f.ManagedBuilds(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("managed identity built with %q, want one build with %q", got, tc.want)
			}
			if _, err := a.Chat(t.Context(), req("m")); err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if got := srv.last(t).Hdr.Get("Authorization"); got != "Bearer "+azuretest.DefaultToken {
				t.Errorf("Authorization = %q", got)
			}
		})
	}
}

func TestEntraErrorClassification(t *testing.T) {
	const tenant = "tenant-secret-marker"
	cause := func(status int) error { return authFailed(status, tenant+" "+testSecret) }
	tests := []struct {
		name     string
		err      error
		cancel   bool
		wantKind gwerr.Kind
		wantCode string
		wantCtx  bool
	}{
		{"caller cancelled is unclassified", errors.New("whatever"), true, "", "", true},
		{"AAD 400", cause(400), false, gwerr.KindAuth, "entra_auth_failed", false},
		{"AAD 401", cause(401), false, gwerr.KindAuth, "entra_auth_failed", false},
		{"AAD 403", cause(403), false, gwerr.KindAuth, "entra_auth_failed", false},
		{"AAD 429", cause(429), false, gwerr.KindQuota, "entra_throttled", false},
		{"AAD 500", cause(500), false, gwerr.KindRetryable, "entra_unreachable", false},
		{"AAD 503", cause(503), false, gwerr.KindRetryable, "entra_unreachable", false},
		{"managed identity unavailable", unavailable(), false, gwerr.KindAuth, "entra_unavailable", false},
		{"transport error", &url.Error{Op: "Post", URL: "https://login.example/" + tenant, Err: timeoutErr{}}, false, gwerr.KindRetryable, "entra_unreachable", false},
		{"anything else", errors.New(tenant + " boom"), false, gwerr.KindUpstream, "entra_error", false},
		{"AAD 404 is anything else", cause(404), false, gwerr.KindUpstream, "entra_error", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			got := classifyTokenError(ctx, tc.err)
			var ge *gwerr.Error
			isGw := errors.As(got, &ge)
			if tc.wantCtx {
				if isGw || !errors.Is(got, context.Canceled) {
					t.Fatalf("got %v, want an unclassified context error", got)
				}
				return
			}
			if !isGw {
				t.Fatalf("got %v, want *gwerr.Error", got)
			}
			if ge.Kind != tc.wantKind || ge.Code != tc.wantCode {
				t.Errorf("kind=%q code=%q, want %q %q", ge.Kind, ge.Code, tc.wantKind, tc.wantCode)
			}
			for _, s := range []string{ge.Message, ge.Error()} {
				if strings.Contains(s, tenant) || strings.Contains(s, testSecret) {
					t.Errorf("message %q leaks the tenant or the secret", s)
				}
			}
			if ge.Err == nil {
				t.Error("cause not attached")
			}
		})
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestContextCancelDuringTokenFetch(t *testing.T) {
	srv := newUpstream(t)
	block := make(chan struct{}) // never closed: only ctx can end the fetch
	entered := make(chan struct{}, 1)
	f := &azuretest.Factory{Block: block, Entered: entered}
	a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: "entra_managed_identity"}, provider.StaticPool())

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := a.Chat(ctx, req("m")); done <- err }()
	<-entered
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	var ge *gwerr.Error
	if errors.As(err, &ge) {
		t.Errorf("a cancelled caller was classified as %v", ge.Kind)
	}
	if n := len(srv.all()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
}

func TestTokenFailureIsOpenPhase(t *testing.T) {
	srv := newUpstream(t)
	f := &azuretest.Factory{Err: authFailed(401, "x")}
	a := build(t, openaiSpec(t), f, provider.Config{BaseURL: srv.URL, AuthMode: "entra_managed_identity"}, provider.StaticPool())
	if _, err := a.Chat(t.Context(), req("m")); gwerr.KindOf(err) != gwerr.KindAuth {
		t.Errorf("Chat error = %v, want auth", err)
	}
	if _, err := a.ChatStream(t.Context(), req("m")); gwerr.KindOf(err) != gwerr.KindAuth {
		t.Errorf("ChatStream error = %v, want auth returned from open", err)
	}
	if n := len(srv.all()); n != 0 {
		t.Errorf("upstream saw %d requests after a token failure", n)
	}
}

func TestUseBeforeInit(t *testing.T) {
	a := New(openaiSpec(t))
	if _, err := a.Chat(t.Context(), req("m")); !errors.Is(err, provider.ErrInvalidConfig) {
		t.Errorf("Chat before Init = %v", err)
	}
	if _, err := a.ChatStream(t.Context(), req("m")); !errors.Is(err, provider.ErrInvalidConfig) {
		t.Errorf("ChatStream before Init = %v", err)
	}
}

func TestListModelsNotSupportedNoNetwork(t *testing.T) {
	a := New(openaiSpec(t))
	// before Init there is no client at all, so any network use would panic or fail
	if _, err := a.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
		t.Errorf("ListModels = %v, want ErrNotSupported", err)
	}
	srv := newUpstream(t)
	b := build(t, openaiSpec(t), nil, provider.Config{BaseURL: srv.URL, AuthMode: "api_key"}, keyPool())
	if _, err := b.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
		t.Errorf("ListModels after Init = %v, want ErrNotSupported", err)
	}
	if n := len(srv.all()); n != 0 {
		t.Errorf("ListModels made %d network calls", n)
	}
}

func TestAzureEmbedNotSupportedWithoutPath(t *testing.T) {
	srv := newUpstream(t)
	a := build(t, openaiSpec(t), nil, provider.Config{BaseURL: srv.URL, AuthMode: "api_key"}, keyPool())
	var er canonical.EmbeddingRequest
	if err := json.Unmarshal([]byte(`{"model":"dep","input":"x"}`), &er); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Embed(t.Context(), &er); !errors.Is(err, provider.ErrNotSupported) {
		t.Errorf("Embed on a chat-only Spec = %v, want ErrNotSupported", err)
	}
	if n := len(srv.all()); n != 0 {
		t.Errorf("Embed made %d network calls", n)
	}
}

func TestRequestNotMutated(t *testing.T) {
	srv := newUpstream(t)
	a := build(t, openaiSpec(t), nil, provider.Config{BaseURL: srv.URL, AuthMode: "api_key"}, keyPool())
	r := req("my dep")
	limit := 16
	r.MaxTokens = &limit
	before, _ := json.Marshal(r)
	if _, err := a.Chat(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	st, err := a.ChatStream(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	after, _ := json.Marshal(r)
	if string(before) != string(after) {
		t.Errorf("request mutated:\nbefore %s\nafter  %s", before, after)
	}
	// max_completion_tokens is the Azure OpenAI default output-limit field
	if !strings.Contains(srv.all()[0].Body, `"max_completion_tokens":16`) {
		t.Errorf("body = %s, want max_completion_tokens", srv.all()[0].Body)
	}
}
