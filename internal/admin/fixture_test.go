package admin_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

const (
	adminEmail    = "admin@example.com"
	adminPassword = "correct horse battery staple"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fx is a real SQLite store behind the real admin handler.
type fx struct {
	built    admin.Deps
	t        *testing.T
	st       *sqlite.Store
	dbPath   string
	h        http.Handler
	cipher   *secrets.Cipher
	hasher   *auth.Hasher
	sessions *auth.Sessions
	clock    *fakeClock
	logs     *syncBuf
	orgID    string
	adminID  string
	token    string // a live admin session
}

type fxOpt func(*admin.Deps, *fx)

func withUI(fsys fs.FS) fxOpt { return func(d *admin.Deps, _ *fx) { d.UI = fsys } }
func withoutCipher() fxOpt    { return func(d *admin.Deps, _ *fx) { d.Cipher = nil } }
func withMaxBody(n int64) fxOpt {
	return func(d *admin.Deps, _ *fx) { d.Options.MaxBodyBytes = n }
}

func testCipher(t *testing.T) *secrets.Cipher {
	t.Helper()
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	c, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// newFxBare opens an empty store: no org, no users, no handler.
func newFxBare(t *testing.T) *fx {
	t.Helper()
	f := &fx{t: t, clock: &fakeClock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}, logs: &syncBuf{}}
	f.dbPath = filepath.Join(t.TempDir(), "gw.db")
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: f.dbPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.st = st
	f.hasher = auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	f.sessions = auth.NewSessions(auth.SessionOptions{Now: f.clock.Now})
	f.cipher = testCipher(t)
	return f
}

func newFx(t *testing.T, opts ...fxOpt) *fx {
	t.Helper()
	ctx := t.Context()
	f := newFxBare(t)
	st := f.st

	res, err := admin.Bootstrap(ctx, st, f.hasher, admin.BootstrapOptions{Email: adminEmail, Password: secrets.NewSecret(adminPassword)})
	if err != nil {
		t.Fatal(err)
	}
	f.orgID, f.adminID = res.OrgID, res.UserID

	d := admin.Deps{
		Store: st, Cipher: f.cipher, Sessions: f.sessions, Hasher: f.hasher,
		Throttle: auth.NewThrottle(auth.ThrottleOptions{Now: f.clock.Now}),
		Logger:   slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:      f.clock.Now,
		Sleep:    func(context.Context, time.Duration) error { return nil },
	}
	for _, o := range opts {
		o(&d, f)
	}
	f.built = d
	f.h = admin.NewHandler(d)
	f.token = f.newSession(f.adminID)
	return f
}

// deps is what the fixture's handler was built from, with change applied.
func (f *fx) deps(change func(*admin.Deps)) admin.Deps {
	d := f.built
	change(&d)
	return d
}

// newSession starts a session directly, without a login round trip.
func (f *fx) newSession(userID string) string {
	tok, _ := f.sessions.Create(userID, f.orgID)
	return tok
}

type resp struct {
	Code   int
	Body   []byte
	Header http.Header
}

func (r resp) JSON(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode %q: %v", r.Body, err)
	}
}

// errCode returns .error.code of an error body.
func (r resp) errCode(t *testing.T) string {
	t.Helper()
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	r.JSON(t, &e)
	return e.Error.Code
}

// req describes one request.
type req struct {
	method, path, token string
	body                any // nil, string/[]byte (raw) or any JSON-marshalable value
	contentType         string
	header              http.Header
	remote              string
	cookie              string
}

func (f *fx) send(r req) resp {
	f.t.Helper()
	var rd io.Reader
	switch b := r.body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			f.t.Fatal(err)
		}
		rd = bytes.NewReader(j)
	}
	hr := httptest.NewRequestWithContext(f.t.Context(), r.method, "http://gw.test"+r.path, rd)
	if r.body != nil {
		ct := r.contentType
		if ct == "" {
			ct = "application/json"
		}
		hr.Header.Set("Content-Type", ct)
	}
	if r.remote != "" {
		hr.RemoteAddr = r.remote
	} else {
		hr.RemoteAddr = "192.0.2.1:5555"
	}
	maps.Copy(hr.Header, r.header)
	if r.token != "" {
		hr.Header.Set("Authorization", "Bearer "+r.token)
	}
	if r.cookie != "" {
		hr.AddCookie(&http.Cookie{Name: "zw_session", Value: r.cookie}) //nolint:gosec // a request cookie in a test; Secure/HttpOnly are response attributes
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, hr)
	return resp{Code: rec.Code, Body: rec.Body.Bytes(), Header: rec.Header()}
}

// do sends an authenticated admin request.
func (f *fx) do(method, path string, body any) resp {
	f.t.Helper()
	return f.send(req{method: method, path: path, token: f.token, body: body})
}

const apiBase = admin.APIPrefix

type idBody struct {
	ID string `json:"id"`
}

// keyBody is a key create request with complete limits, everything unlimited,
// overridden by extra.
func keyBody(name string, extra ...map[string]any) map[string]any {
	b := map[string]any{
		"name": name, "allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0},
		"unlimited_budget": true, "expires_at": nil,
	}
	for _, e := range extra {
		maps.Copy(b, e)
	}
	return b
}

// must checks the status and returns the decoded id.
func (f *fx) must(r resp, want int) string {
	f.t.Helper()
	if r.Code != want {
		f.t.Fatalf("status = %d, want %d; body %s", r.Code, want, r.Body)
	}
	var b idBody
	if len(r.Body) > 0 {
		_ = json.Unmarshal(r.Body, &b)
	}
	return b.ID
}

func (f *fx) mkProvider(slug string) string {
	f.t.Helper()
	return f.must(f.do("POST", apiBase+"/providers", map[string]any{
		"slug": slug, "type": "openai-compatible", "base_url": "http://127.0.0.1:9/v1",
		"settings": map[string]any{"auth_mode": "api_key"},
	}), 201)
}

func (f *fx) mkModel(providerID, name string) string {
	f.t.Helper()
	return f.must(f.do("POST", apiBase+"/models", map[string]any{"provider_id": providerID, "name": name}), 201)
}

func (f *fx) mkKey(name string) (id, plaintext string) {
	f.t.Helper()
	r := f.do("POST", apiBase+"/keys", keyBody(name))
	id = f.must(r, 201)
	var k struct {
		Key string `json:"key"`
	}
	r.JSON(f.t, &k)
	return id, k.Key
}

// otherOrg creates a second org with a provider, model, key and credential,
// seeded straight through the store.
type otherOrg struct{ orgID, providerID, modelID, keyID, credID string }

func (f *fx) seedOtherOrg() otherOrg {
	f.t.Helper()
	ctx := context.Background()
	o, err := f.st.CreateOrg(ctx, store.Org{Slug: "other", Name: "Other"})
	if err != nil {
		f.t.Fatal(err)
	}
	p, err := f.st.CreateProvider(ctx, store.Provider{OrgID: o.ID, Slug: "theirs", Type: "openai-compatible", Name: "t", BaseURL: "http://127.0.0.1:9/v1", Enabled: true})
	if err != nil {
		f.t.Fatal(err)
	}
	m, err := f.st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "m", Enabled: true})
	if err != nil {
		f.t.Fatal(err)
	}
	gk, err := secrets.GenerateKey()
	if err != nil {
		f.t.Fatal(err)
	}
	k, err := f.st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: o.ID, Name: "k", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	if err != nil {
		f.t.Fatal(err)
	}
	cid := store.NewID(store.PrefixCredential)
	ct, err := f.cipher.Encrypt(secrets.NewSecret("x"), secrets.CredentialAAD(cid))
	if err != nil {
		f.t.Fatal(err)
	}
	c, err := f.st.CreateCredential(ctx, store.ProviderCredential{ID: cid, ProviderID: p.ID, Ciphertext: ct, KeyVersion: 1, Weight: 1, Enabled: true})
	if err != nil {
		f.t.Fatal(err)
	}
	return otherOrg{o.ID, p.ID, m.ID, k.ID, c.ID}
}
