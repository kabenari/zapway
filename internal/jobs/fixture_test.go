package jobs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	_ "github.com/zapway/zapway/providers/openaicompat" // registers openai-compatible
)

const (
	sentinelPrompt = "SENTINEL-PROMPT-7f3a"
	sentinelReply  = "SENTINEL-REPLY-91bc"
	// price is 1 USD per million tokens, so one okChat reply (11 in, 7 out)
	// costs 18000 nano-USD.
	price    = `{"input_per_mtok":1,"output_per_mtok":1}`
	reply18k = 18_000
)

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

type recorder struct{ ch chan telemetry.Event }

func (r *recorder) Emit(ev telemetry.Event) {
	select {
	case r.ch <- ev:
	default:
	}
}

func (r *recorder) next(t testing.TB) telemetry.Event {
	t.Helper()
	select {
	case ev := <-r.ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no usage event emitted")
		return telemetry.Event{}
	}
}

type holder struct {
	p atomic.Pointer[snapshot.Snapshot]
}

func (h *holder) Current() *snapshot.Snapshot { return h.p.Load() }

// env is a seeded store with one org and one key, and its snapshot.
type env struct {
	t            testing.TB
	st           *sqlite.Store
	dec          *secrets.Cipher
	hold         *holder
	events       *recorder
	logs         *syncBuffer
	version      uint64
	orgID, keyID string
	token        string
}

type upstreamRecorder struct{ calls atomic.Int32 }

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func okChat(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"r","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
}

func newEnv(t testing.TB) *env {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	must(t, err)
	dec, err := secrets.NewCipher(mk)
	must(t, err)
	e := &env{t: t, st: st, dec: dec, hold: &holder{}, events: &recorder{ch: make(chan telemetry.Event, 64)}, logs: &syncBuffer{}}
	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	must(t, err)
	e.orgID = org.ID
	e.keyID, e.token = e.addKey("ok")
	return e
}

func (e *env) addKey(name string) (id, token string) {
	e.t.Helper()
	gk, err := secrets.GenerateKey()
	must(e.t, err)
	k, err := e.st.CreateVirtualKey(context.Background(), store.VirtualKey{OrgID: e.orgID, Name: name, KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	must(e.t, err)
	e.setPolicy(store.ScopeKey, k.ID, `{}`)
	return k.ID, gk.Plaintext.Reveal()
}

func (e *env) rebuild() {
	e.t.Helper()
	e.version++
	s, err := snapshot.Build(context.Background(), e.st, e.dec, e.version, time.Now())
	must(e.t, err)
	e.hold.p.Store(s)
}

// setPolicy upserts a policy, stating for a key every limit body leaves out.
func (e *env) setPolicy(scope store.ScopeType, id, body string) {
	e.t.Helper()
	got := map[string]any{"allow": []string{"*"}, "rate_limits": map[string]int{"rpm": 0, "tpm": 0}, "unlimited_budget": true}
	must(e.t, json.Unmarshal([]byte(body), &got))
	b, err := json.Marshal(got)
	must(e.t, err)
	_, err = e.st.UpsertPolicy(context.Background(), scope, id, b)
	must(e.t, err)
	e.rebuild()
}

func (e *env) setBudget(scope store.ScopeType, id string, period store.Period, limit, spent int64) {
	e.t.Helper()
	_, err := e.st.UpsertBudget(context.Background(), store.Budget{ScopeType: scope, ScopeID: id, Period: period, LimitNanoUSD: limit, SpentNanoUSD: spent})
	must(e.t, err)
	e.rebuild()
}

// addUpstream adds provider slug with one priced model "m" served by h.
func (e *env) addUpstream(slug string, h http.HandlerFunc, pricing string) *upstreamRecorder {
	e.t.Helper()
	ctx := context.Background()
	rec := &upstreamRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.calls.Add(1)
		h(w, r)
	}))
	e.t.Cleanup(srv.Close)
	p, err := e.st.CreateProvider(ctx, store.Provider{OrgID: e.orgID, Slug: slug, Type: "openai-compatible", Name: slug, BaseURL: srv.URL + "/v1", Enabled: true})
	must(e.t, err)
	_, err = e.st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "up-m", Enabled: true, PricingOverride: json.RawMessage(pricing)})
	must(e.t, err)
	e.rebuild()
	return rec
}

func (e *env) send(token, method, url, body string) *http.Response {
	e.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
	must(e.t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	must(e.t, err)
	return resp
}

func readAll(t testing.TB, r *http.Response) string {
	t.Helper()
	defer func() { _ = r.Body.Close() }()
	b, err := io.ReadAll(r.Body)
	must(t, err)
	return string(b)
}
