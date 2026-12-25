package vertex

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
)

// Synthetic identities and tokens. None is real; they only need to be
// recognisable so a leak is easy to spot.
const (
	testProject    = "zw-test-project"
	testRegion     = "us-central1"
	testSettings   = `{"project_id":"zw-test-project","region":"us-central1"}`
	keyEmail       = "zw-key@zw-test-project.iam.gserviceaccount.com"
	keyID          = "0123456789abcdef0123456789abcdef01234567"
	adcEmail       = "zw-adc@zw-test-project.iam.gserviceaccount.com"
	targetEmail    = "zw-target@zw-test-project.iam.gserviceaccount.com"
	userEmail      = "someone@example.com"
	metaEmail      = "zw-meta@zw-test-project.iam.gserviceaccount.com"
	fakeAccessTok  = "zw-fake-access-token"
	fakeImpersTok  = "zw-fake-impersonated-token"
	fakeADCToken   = "zw-fake-adc-token" //nolint:gosec // G101: a synthetic marker
	impersonateSet = `{"project_id":"zw-test-project","region":"us-central1","target_service_account":"` + targetEmail + `"}`
)

var testKeyPEM = sync.OnceValue(func() string {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
})

// keyJSON is a service-account key file with a freshly generated private key.
func keyJSON() string {
	b, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": testProject, "private_key_id": keyID,
		"private_key": testKeyPEM(), "client_email": keyEmail, "client_id": "1",
		"token_uri": googleTokenURI,
	})
	return string(b)
}

// fakeClock is a settable clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Now()} }

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// recorded is one request a fake saw.
type recorded struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

func record(r *http.Request) recorded {
	b, _ := io.ReadAll(r.Body)
	return recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: b}
}

// fakeGoogle serves the token endpoint, IAM Credentials, tokeninfo and the
// metadata server.
type fakeGoogle struct {
	srv   *httptest.Server
	clock *fakeClock

	mu                                         sync.Mutex
	tokenStatus, iamStatus                     int // 0 means 200
	infoEmail, metadataEmail                   string
	tokenCalls, iamCalls, infoCalls, metaCalls int
	iam, info                                  []recorded
	infoURLs                                   []string
}

func newFakeGoogle(t *testing.T, clock *fakeClock) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{clock: clock}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.tokenCalls++
		n, st := g.tokenCalls, g.tokenStatus
		g.mu.Unlock()
		_ = r.ParseForm()
		if st != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"synthetic"}`)
			return
		}
		if r.Form.Get("assertion") == "" {
			http.Error(w, "no assertion", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"%s-%d","token_type":"Bearer","expires_in":3600}`, fakeAccessTok, n)
	})
	mux.HandleFunc("POST /v1/projects/-/serviceAccounts/{rest}", func(w http.ResponseWriter, r *http.Request) {
		rec := record(r)
		rec.Path = r.URL.EscapedPath()
		g.mu.Lock()
		g.iamCalls++
		g.iam = append(g.iam, rec)
		n, st := g.iamCalls, g.iamStatus
		g.mu.Unlock()
		if st != 0 {
			w.WriteHeader(st)
			_, _ = io.WriteString(w, `{"error":{"code":1,"message":"synthetic","status":"X"}}`)
			return
		}
		exp := g.clock.now().Add(time.Hour).UTC().Format(time.RFC3339)
		_, _ = fmt.Fprintf(w, `{"accessToken":"%s-%d","expireTime":"%s"}`, fakeImpersTok, n, exp)
	})
	mux.HandleFunc("POST /tokeninfo", func(w http.ResponseWriter, r *http.Request) {
		rec := record(r)
		g.mu.Lock()
		g.infoCalls++
		g.info = append(g.info, rec)
		g.infoURLs = append(g.infoURLs, r.URL.String())
		email := g.infoEmail
		g.mu.Unlock()
		if email == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, `{"email":%q}`, email)
	})
	mux.HandleFunc("GET /computeMetadata/v1/instance/service-accounts/default/email", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.metaCalls++
		email := g.metadataEmail
		g.mu.Unlock()
		if r.Header.Get("Metadata-Flavor") != "Google" || email == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, email)
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGoogle) options() []Option {
	return []Option{
		WithTokenURL(g.srv.URL + "/token"),
		WithIAMEndpoint(g.srv.URL),
		WithTokenInfoEndpoint(g.srv.URL + "/tokeninfo"),
		WithClock(g.clock.now),
	}
}

func (g *fakeGoogle) counts() (token, iam, info, meta int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tokenCalls, g.iamCalls, g.infoCalls, g.metaCalls
}

func (g *fakeGoogle) host() string { return strings.TrimPrefix(g.srv.URL, "http://") }

// upstream is a fake Vertex endpoint.
type upstream struct {
	srv *httptest.Server

	mu      sync.Mutex
	reqs    []recorded
	handler http.HandlerFunc
}

func newUpstream(t *testing.T, h http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{handler: h}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := record(r)
		rec.Path = r.URL.EscapedPath()
		u.mu.Lock()
		u.reqs = append(u.reqs, rec)
		h := u.handler
		u.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(rec.Body))
		h(w, r)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) requests() []recorded {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]recorded(nil), u.reqs...)
}

func (u *upstream) set(h http.HandlerFunc) {
	u.mu.Lock()
	u.handler = h
	u.mu.Unlock()
}

func jsonReply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func sseReply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}
}

// spyPool records Pick and Report calls.
type spyPool struct {
	inner   provider.CredentialPool
	mu      sync.Mutex
	picks   int
	reports []error
}

func (p *spyPool) Pick(ctx context.Context) (provider.Credential, error) {
	p.mu.Lock()
	p.picks++
	p.mu.Unlock()
	return p.inner.Pick(ctx)
}

func (p *spyPool) Report(_ string, err error) {
	p.mu.Lock()
	p.reports = append(p.reports, err)
	p.mu.Unlock()
}

func (p *spyPool) counts() (picks, reports int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.picks, len(p.reports)
}

func keyPool(secret string) *spyPool {
	return &spyPool{inner: provider.StaticPool(provider.Credential{ID: "cred-1", Label: "k", Secret: secrets.NewSecret(secret), Weight: 1})}
}

func emptyPool() *spyPool { return &spyPool{inner: provider.StaticPool()} }

// adcCreds builds fake ADC credentials. adcJSON may be nil (metadata-server
// style credentials).
func adcCreds(adcJSON string, token string) *google.Credentials {
	c := &google.Credentials{
		ProjectID:   testProject,
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token, TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}),
	}
	if adcJSON != "" {
		c.JSON = []byte(adcJSON)
	}
	return c
}

func adcSAJSON() string {
	return `{"type":"service_account","client_email":"` + adcEmail + `"}`
}

func adcLoaderOf(c *google.Credentials, err error) Option {
	return WithADCLoader(func(context.Context, ...string) (*google.Credentials, error) { return c, err })
}

// rig is an adapter wired to the fakes.
type rig struct {
	a     *Adapter
	pool  *spyPool
	g     *fakeGoogle
	up    *upstream
	clock *fakeClock
}

// newRig builds and Inits an adapter in mode. extra options come after the
// fakes' options, so they can override them. up may be nil.
func newRig(t *testing.T, mode, settingsJSON string, up *upstream, extra ...Option) *rig {
	t.Helper()
	clock := newClock()
	g := newFakeGoogle(t, clock)
	opts := append(g.options(), adcLoaderOf(adcCreds(adcSAJSON(), fakeADCToken), nil))
	opts = append(opts, extra...)
	a, ok := New(opts...).(*Adapter)
	if !ok {
		t.Fatal("New did not return *Adapter")
	}
	pool := emptyPool()
	if mode == modeKey {
		pool = keyPool(keyJSON())
	}
	cfg := provider.Config{Slug: "vertex-test", AuthMode: mode, Settings: json.RawMessage(settingsJSON)}
	if up != nil {
		cfg.BaseURL = up.srv.URL
	}
	if err := a.Init(cfg, pool); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return &rig{a: a, pool: pool, g: g, up: up, clock: clock}
}
