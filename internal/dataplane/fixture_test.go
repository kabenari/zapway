package dataplane

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/affinity"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
	_ "github.com/zapway/zapway/providers/openaicompat" // registers openai-compatible
)

// Sentinels that must never appear in logs or events.
const (
	sentinelPrompt = "SENTINEL-PROMPT-7f3a"
	sentinelReply  = "SENTINEL-REPLY-91bc"
	providerSecret = "sk-test-provider-secret-0001"
)

// syncBuffer is a bytes.Buffer safe for slog from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// recorder is a telemetry.Sink that hands events to the test over a channel,
// so tests wait on the event rather than sleeping.
type recorder struct{ ch chan telemetry.Event }

func newRecorder() *recorder { return &recorder{ch: make(chan telemetry.Event, 64)} }

func (r *recorder) Emit(ev telemetry.Event) {
	select {
	case r.ch <- ev:
	default:
	}
}

func (r *recorder) next(t *testing.T) telemetry.Event {
	t.Helper()
	select {
	case ev := <-r.ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no usage event emitted")
		return telemetry.Event{}
	}
}

// holder is a settable SnapshotSource, so tests can swap snapshots without the
// asynchronous manager.
type holder struct {
	p atomic.Pointer[snapshot.Snapshot]
}

func (h *holder) Current() *snapshot.Snapshot { return h.p.Load() }

// env is a seeded store, a snapshot and a data-plane handler in front of a
// fake upstream.
type env struct {
	aff     *affinity.Table // nil: the gateway keeps its own
	t       testing.TB
	st      *sqlite.Store
	dec     *secrets.Cipher
	hold    *holder
	version uint64

	upstream *httptest.Server
	events   *recorder
	logs     *syncBuffer
	handler  http.Handler
	reg      *provider.Registry
	adm      *policy.Admitter

	orgID, otherOrgID string
	token             string // plaintext virtual key, valid
	disabledToken     string
	expiredToken      string
	keyID, userID     string
	teamID            string
	mockProvID        string // provider "mock", has a credential
	localProvID       string // provider "local", no credential
}

type envOpts struct {
	opts     Options
	registry *provider.Registry
	now      func() time.Time
	pricing  *pricing.Catalog
	health   router.Health
}

func testCipher(t testing.TB) *secrets.Cipher {
	t.Helper()
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 7)
	}
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(b))
	if err != nil {
		t.Fatal(err)
	}
	c, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newEnv seeds the store and starts a fake upstream served by up.
//
//	mock/gpt-test           org A, provider "mock" with one credential, upstream id "up-gpt"
//	local/llama             org A, provider "local" without a credential, upstream id "llama3.2"
//	huggingface/meta-llama/Llama-3.1-8B   org A, nested slug
//	mock/disabled-model     org A, model disabled
//	off/any                 org A, provider disabled
//	other/theirs            org B
func newEnv(t testing.TB, up http.Handler, eo envOpts) *env {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })

	e := &env{t: t, st: st, dec: testCipher(t), hold: &holder{}, events: newRecorder(), logs: &syncBuffer{}}
	e.upstream = httptest.NewServer(up)
	t.Cleanup(e.upstream.Close)

	orgA, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	must(t, err)
	orgB, err := st.CreateOrg(ctx, store.Org{Slug: "other", Name: "Other"})
	must(t, err)
	team, err := st.CreateTeam(ctx, store.Team{OrgID: orgA.ID, Slug: "core", Name: "Core"})
	must(t, err)
	user, err := st.CreateUser(ctx, store.User{OrgID: orgA.ID, Email: "dev@example.test", Name: "Dev", Role: store.RoleAdmin, AuthSource: "local"})
	must(t, err)
	e.orgID, e.otherOrgID, e.teamID, e.userID = orgA.ID, orgB.ID, team.ID, user.ID

	mkKey := func(name string, mut func(*store.VirtualKey)) (string, string) {
		gk, err := secrets.GenerateKey()
		must(t, err)
		vk := store.VirtualKey{OrgID: orgA.ID, Name: name, KeyHash: gk.Hash, KeyPrefix: gk.Prefix}
		mut(&vk)
		got, err := st.CreateVirtualKey(ctx, vk)
		must(t, err)
		return gk.Plaintext.Reveal(), got.ID
	}
	e.token, e.keyID = mkKey("ok", func(vk *store.VirtualKey) { vk.UserID, vk.TeamID = &user.ID, &team.ID })
	e.disabledToken, _ = mkKey("disabled", func(vk *store.VirtualKey) { vk.Disabled = true })
	e.expiredToken, _ = mkKey("expired", func(vk *store.VirtualKey) { vk.ExpiresAt = time.Now().Add(-time.Hour) })
	// The valid key states every limit, or the data plane refuses it.
	_, err = st.UpsertPolicy(ctx, store.ScopeKey, e.keyID, json.RawMessage(completeLimits))
	must(t, err)

	base := e.upstream.URL + "/v1"
	prov := func(org, slug string, enabled bool, settings string) store.Provider {
		p := store.Provider{OrgID: org, Slug: slug, Type: "openai-compatible", Name: slug, BaseURL: base, Enabled: enabled}
		if settings != "" {
			p.Settings = json.RawMessage(settings)
		}
		got, err := st.CreateProvider(ctx, p)
		must(t, err)
		return got
	}
	model := func(p store.Provider, name, upstream string, enabled bool) {
		_, err := st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: name, UpstreamID: upstream, Enabled: enabled})
		must(t, err)
	}
	mock := prov(orgA.ID, "mock", true, "")
	model(mock, "gpt-test", "up-gpt", true)
	model(mock, "disabled-model", "up-disabled", false)
	credID := store.NewID(store.PrefixCredential)
	ct, err := e.dec.Encrypt(secrets.NewSecret(providerSecret), secrets.CredentialAAD(credID))
	must(t, err)
	_, err = st.CreateCredential(ctx, store.ProviderCredential{ID: credID, ProviderID: mock.ID, Label: "primary", Ciphertext: ct, KeyVersion: e.dec.KeyVersion(), Weight: 1, Enabled: true})
	must(t, err)
	local := prov(orgA.ID, "local", true, "")
	model(local, "llama", "llama3.2", true)
	hf := prov(orgA.ID, "huggingface", true, "")
	model(hf, "meta-llama/Llama-3.1-8B", "meta-llama/Llama-3.1-8B", true)
	off := prov(orgA.ID, "off", false, "")
	model(off, "any", "any", true)
	other := prov(orgB.ID, "other", true, "")
	model(other, "theirs", "theirs", true)
	e.mockProvID, e.localProvID = mock.ID, local.ID

	e.reg = eo.registry
	if e.reg == nil {
		e.reg = provider.Default()
	}
	e.rebuild()
	e.adm = policy.NewAdmitter(policy.AdmitterOptions{Now: eo.now})
	logger := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.handler = NewHandler(Deps{
		Snapshots: e.hold,
		Providers: e.reg,
		Usage:     e.events,
		Pricing:   eo.pricing,
		Admitter:  e.adm,
		Health:    eo.health,
		Logger:    logger,
		Options:   eo.opts,
		Now:       eo.now,
	})
	return e
}

// rebuild publishes a fresh snapshot built from the store.
func (e *env) rebuild() {
	e.t.Helper()
	e.version++
	s, err := snapshot.Build(context.Background(), e.st, e.dec, e.version, time.Now())
	must(e.t, err)
	e.hold.p.Store(s)
}

// addUpstream adds provider slug in org A with one model "m" (slug "<slug>/m",
// upstream id "up-gpt") served by its own fake upstream, and publishes a
// snapshot. override, when set, is the model's pricing_override.
func (e *env) addUpstream(slug string, h http.HandlerFunc, override ...string) *upstreamRecorder {
	e.t.Helper()
	ctx := e.t.Context()
	rec := &upstreamRecorder{handler: h}
	srv := httptest.NewServer(rec)
	e.t.Cleanup(srv.Close)
	p, err := e.st.CreateProvider(ctx, store.Provider{OrgID: e.orgID, Slug: slug, Type: "openai-compatible", Name: slug, BaseURL: srv.URL + "/v1", Enabled: true})
	must(e.t, err)
	m := store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "up-gpt", Enabled: true}
	if len(override) > 0 {
		m.UpstreamID, m.PricingOverride = "up-"+slug, json.RawMessage(override[0])
	}
	_, err = e.st.CreateModel(ctx, m)
	must(e.t, err)
	e.rebuild()
	return rec
}

// addCredential adds an enabled credential with a known secret to provider
// slug in org A and publishes a snapshot. It returns the credential id.
func (e *env) addCredential(slug, label, secret string, weight int) string {
	e.t.Helper()
	_, p := provFor(e.t, e, slug)
	id := store.NewID(store.PrefixCredential)
	ct, err := e.dec.Encrypt(secrets.NewSecret(secret), secrets.CredentialAAD(id))
	must(e.t, err)
	_, err = e.st.CreateCredential(e.t.Context(), store.ProviderCredential{ID: id, ProviderID: p.ID, Label: label, Ciphertext: ct, KeyVersion: e.dec.KeyVersion(), Weight: weight, Enabled: true})
	must(e.t, err)
	e.rebuild()
	return id
}

// stepClock is a settable clock shared by the data plane and its credential
// pools, so cooldown expiry is an Advance and never a sleep.
type stepClock struct {
	mu sync.Mutex
	t  time.Time
}

func newStepClock() *stepClock {
	return &stepClock{t: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *stepClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// setConfig stores a routing config in org A and returns its id.
func (e *env) setConfig(name, body string) string {
	e.t.Helper()
	c, err := e.st.CreateConfig(e.t.Context(), store.Config{OrgID: e.orgID, Name: name, Body: json.RawMessage(body)})
	must(e.t, err)
	e.rebuild()
	return c.ID
}

// setAlias points alias name at a config and publishes a snapshot.
func (e *env) setAlias(name, cfgID string) {
	e.t.Helper()
	_, err := e.st.CreateAlias(e.t.Context(), store.Alias{OrgID: e.orgID, Name: name, ConfigID: cfgID})
	must(e.t, err)
	e.rebuild()
}

// setKeyConfig attaches a config to the test key.
func (e *env) setKeyConfig(cfgID string) {
	e.t.Helper()
	k, err := e.st.GetVirtualKey(e.t.Context(), e.keyID)
	must(e.t, err)
	k.ConfigID = &cfgID
	_, err = e.st.UpdateVirtualKey(e.t.Context(), k)
	must(e.t, err)
	e.rebuild()
}

// completeLimits is the key policy that states every limit and restricts
// nothing.
const completeLimits = `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`

// completed fills the limits a key policy body leaves out from completeLimits,
// so a test states only what it is about. A body that is not a JSON object is
// returned unchanged.
func completed(t testing.TB, body string) string {
	t.Helper()
	var got, def map[string]any
	if json.Unmarshal([]byte(body), &got) != nil || got == nil {
		return body
	}
	must(t, json.Unmarshal([]byte(completeLimits), &def))
	if rl, ok := got["rate_limits"].(map[string]any); ok {
		for k, v := range def["rate_limits"].(map[string]any) {
			if _, set := rl[k]; !set {
				rl[k] = v
			}
		}
	}
	for k, v := range def {
		if _, set := got[k]; !set {
			got[k] = v
		}
	}
	b, err := json.Marshal(got)
	must(t, err)
	return string(b)
}

// setPolicy upserts the policy body of one scope and publishes a fresh
// snapshot, so the next request sees it. A key policy is completed first; use
// setRawPolicy to store an incomplete one.
func (e *env) setPolicy(scope store.ScopeType, id, body string) {
	e.t.Helper()
	if scope == store.ScopeKey {
		body = completed(e.t, body)
	}
	e.setRawPolicy(scope, id, body)
}

// setRawPolicy is setPolicy storing body as given.
func (e *env) setRawPolicy(scope store.ScopeType, id, body string) {
	e.t.Helper()
	_, err := e.st.UpsertPolicy(e.t.Context(), scope, id, json.RawMessage(body))
	must(e.t, err)
	e.rebuild()
}

// setBudget upserts one budget and publishes a fresh snapshot. Spent seeds a new
// row; on an existing row only the limit changes (the store keeps spent).
func (e *env) setBudget(scope store.ScopeType, id string, period store.Period, limit, spent int64) {
	e.t.Helper()
	_, err := e.st.UpsertBudget(e.t.Context(), store.Budget{ScopeType: scope, ScopeID: id, Period: period, LimitNanoUSD: limit, SpentNanoUSD: spent})
	must(e.t, err)
	e.rebuild()
}

// budget returns the live ledger state of one budget.
func (e *env) budget(scope store.ScopeType, id string, period store.Period) policy.BudgetState {
	e.t.Helper()
	s, ok := e.adm.BudgetState(scope, id, period)
	if !ok {
		e.t.Fatalf("no ledger entry for %s %s %s", scope, id, period)
	}
	return s
}

// post sends a chat request through the handler over a real listener so
// streaming and flushing behave as in production.
func (e *env) server() *httptest.Server {
	srv := httptest.NewServer(e.handler)
	e.t.Cleanup(srv.Close)
	return srv
}

// do posts body to the data plane at srv with the valid key and returns the
// response; the caller closes the body.
func (e *env) do(srv *httptest.Server, body string, hdr ...string) *reply {
	e.t.Helper()
	return e.doCtx(e.t.Context(), srv, e.token, body, hdr...)
}

// reply is the part of an HTTP response the tests read. Tests read Body to the
// end, which closes it (see readAll).
type reply struct {
	StatusCode int
	Header     http.Header
	Body       io.ReadCloser
}

func (e *env) doCtx(ctx context.Context, srv *httptest.Server, token, body string, hdr ...string) *reply {
	e.t.Helper()
	return e.doPathCtx(ctx, srv, token, http.MethodPost, "/v1/chat/completions", body, hdr...)
}

// doPath sends method path with the valid key.
func (e *env) doPath(srv *httptest.Server, method, path, body string, hdr ...string) *reply {
	e.t.Helper()
	return e.doPathCtx(e.t.Context(), srv, e.token, method, path, body, hdr...)
}

// addModel adds a model to an existing org A provider and publishes a snapshot.
// override, when set, is the model's pricing_override.
func (e *env) addModel(providerSlug, name, upstream string, override ...string) {
	e.t.Helper()
	_, p := provFor(e.t, e, providerSlug)
	m := store.Model{ProviderID: p.ID, Name: name, UpstreamID: upstream, Enabled: true}
	if len(override) > 0 {
		m.PricingOverride = json.RawMessage(override[0])
	}
	_, err := e.st.CreateModel(e.t.Context(), m)
	must(e.t, err)
	e.rebuild()
}

func (e *env) doPathCtx(ctx context.Context, srv *httptest.Server, token, method, path, body string, hdr ...string) *reply {
	e.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, rd)
	must(e.t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // Body is handed to the caller in reply and closed by readAll
	must(e.t, err)
	return &reply{StatusCode: resp.StatusCode, Header: resp.Header, Body: resp.Body}
}

func readAll(t testing.TB, r io.ReadCloser) string {
	t.Helper()
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	must(t, err)
	return string(b)
}

// chatBody builds a request body with the sentinel prompt.
func chatBody(model string, extra string) string {
	b := `{"model":"` + model + `","messages":[{"role":"user","content":"` + sentinelPrompt + `"}]`
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

// upstreamRecorder captures what the fake upstream saw.
type upstreamRecorder struct {
	mu      sync.Mutex
	bodies  []string
	auths   []string
	calls   atomic.Int32
	handler http.HandlerFunc
}

func (u *upstreamRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.bodies = append(u.bodies, string(b))
	u.auths = append(u.auths, r.Header.Get("Authorization"))
	u.mu.Unlock()
	u.calls.Add(1)
	u.handler(w, r)
}

func (u *upstreamRecorder) lastBody() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) == 0 {
		return ""
	}
	return u.bodies[len(u.bodies)-1]
}

func (u *upstreamRecorder) lastAuth() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.auths) == 0 {
		return ""
	}
	return u.auths[len(u.auths)-1]
}

// okChat answers a non-stream request with usage 11/7/18.
func okChat(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"chatcmpl-up","object":"chat.completion","created":1,"model":"up-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"`+sentinelReply+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
}

// sseFrames writes frames as SSE with a flush after each.
func sseFrames(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	writeFrames(w, frames...)
}

// writeFrames writes SSE frames with a flush after each.
func writeFrames(w http.ResponseWriter, frames ...string) {
	for _, f := range frames {
		_, _ = io.WriteString(w, "data: "+f+"\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
}

func chunkJSON(content string) string {
	return `{"id":"chatcmpl-up","object":"chat.completion.chunk","created":1,"model":"up-gpt","choices":[{"index":0,"delta":{"content":"` + content + `"},"finish_reason":null}]}`
}

const (
	roleChunk   = `{"id":"chatcmpl-up","object":"chat.completion.chunk","created":1,"model":"up-gpt","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`
	finishChunk = `{"id":"chatcmpl-up","object":"chat.completion.chunk","created":1,"model":"up-gpt","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	usageChunk  = `{"id":"chatcmpl-up","object":"chat.completion.chunk","created":1,"model":"up-gpt","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`
)
