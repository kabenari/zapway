package reqtypes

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

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"

	_ "github.com/zapway/zapway/providers/all" // registers the providers
)

const (
	canary = "canary-7c1e-do-not-keep"
	reply  = "canary-reply-55aa"
	price  = `{"input_per_mtok":2,"output_per_mtok":8}`
	limits = `{"allow":["*/*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true`
)

// decider is a fake provider: chat requests get an ordinary reply, decision
// requests the difficulty and kind it is told to give.
type decider struct {
	mu      sync.Mutex
	bodies  []string // decision requests it got
	answer  func(input string) (difficulty, kind string)
	status  int // of decision requests; 0 is 200
	echo    bool
	release chan struct{} // when set, decision requests wait for it
	arrived chan struct{}
}

func (d *decider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	systemOne := strings.HasSuffix(r.URL.Path, "/systemone")
	if !systemOne && !strings.HasSuffix(r.URL.Path, "/decisions") {
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"up","choices":[{"index":0,"message":{"role":"assistant","content":"`+reply+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100}}`)
		return
	}
	d.mu.Lock()
	d.bodies = append(d.bodies, string(raw))
	answer, status, echo, release, arrived := d.answer, d.status, d.echo, d.release, d.arrived
	d.mu.Unlock()
	if arrived != nil {
		arrived <- struct{}{}
	}
	if release != nil {
		<-release
	}
	if status != 0 {
		w.WriteHeader(status)
		msg := "no"
		if echo {
			msg = string(raw)
		}
		b, _ := json.Marshal(map[string]any{"error": map[string]string{"message": msg, "type": "server_error"}})
		_, _ = w.Write(b)
		return
	}
	var req struct {
		Input json.RawMessage `json:"input"`
		State json.RawMessage `json:"state"`
	}
	_ = json.Unmarshal(raw, &req)
	difficulty, kind := "simple", "chat"
	if answer != nil {
		difficulty, kind = answer(string(req.Input) + string(req.State))
	}
	dj, _ := json.Marshal(difficulty)
	kj, _ := json.Marshal(kind)
	// The two providers of the tests spell their answers differently.
	if systemOne {
		_, _ = io.WriteString(w, `{"model":"up","answers":{"q0":{"type":"choice","choice":`+string(dj)+`,"confidence":0.9},"q1":{"type":"choice","choice":`+string(kj)+`,"confidence":0.8}},"usage":{"input_tokens":100,"output_tokens":10}}`)
		return
	}
	_, _ = io.WriteString(w, `{"model":"up","answers":[{"type":"choice","name":"difficulty","choice":`+string(dj)+`,"confidence":0.9},{"type":"choice","name":"kind","choice":`+string(kj)+`,"confidence":0.8}],"usage":{"input_tokens":100,"output_tokens":10}}`)
}

func (d *decider) calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.bodies...)
}

func (d *decider) set(f func()) { d.mu.Lock(); defer d.mu.Unlock(); f() }

type events struct{ ch chan telemetry.Event }

func (e events) Emit(v telemetry.Event) { e.ch <- v }

type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type env struct {
	t               *testing.T
	st              store.Store
	dbPath          string
	cipher          *secrets.Cipher
	snaps           *holder
	w               *Worker
	gw              *dataplane.Gateway
	srv             *httptest.Server
	d               *decider
	events          events
	logs            *logBuffer
	orgID           string
	keyID, payKeyID string
	token           string
	settings        store.RequestTypeSettings
}

// get unwraps a setup call; a failure panics and so fails the test.
func get[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// newTestEnv is a gateway with a chat key that is labelled, a pay key, and the
// decision providers dec (openai) and ts (typesafe), each with model m.
func newTestEnv(t *testing.T) *env {
	t.Helper()
	ctx := t.Context()
	e := &env{t: t, d: &decider{}, logs: &logBuffer{}, events: events{ch: make(chan telemetry.Event, 1024)},
		dbPath: filepath.Join(t.TempDir(), "gw.db")}
	st := get(sqlite.Open(ctx, sqlite.Options{Path: e.dbPath}))
	t.Cleanup(func() { _ = st.Close() })
	e.st = st
	mk := get(secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))))
	e.cipher = get(secrets.NewCipher(mk))
	up := httptest.NewServer(e.d)
	t.Cleanup(up.Close)
	org := get(st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"}))
	e.orgID = org.ID
	for slug, typ := range map[string]string{"dec": "openai", "ts": "typesafe", "chat": "openai-compatible"} {
		p := get(st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: slug, Type: typ, Name: slug, BaseURL: up.URL + "/" + slug + "/v1", Enabled: true}))
		get(st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "m", Enabled: true, PricingOverride: json.RawMessage(price)}))
		id := store.NewID(store.PrefixCredential)
		ct := get(e.cipher.Encrypt(secrets.NewSecret("sk-made-up"), secrets.CredentialAAD(id)))
		get(st.CreateCredential(ctx, store.ProviderCredential{ID: id, ProviderID: p.ID, Label: "k", Ciphertext: ct, KeyVersion: e.cipher.KeyVersion(), Weight: 1, Enabled: true}))
	}
	mkKey := func(name string) (string, string) {
		gk := get(secrets.GenerateKey())
		k := get(st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: name, KeyHash: gk.Hash, KeyPrefix: gk.Prefix}))
		return gk.Plaintext.Reveal(), k.ID
	}
	e.token, e.keyID = mkKey("app")
	_, e.payKeyID = mkKey("labels")
	e.policy(e.keyID, "")
	e.policy(e.payKeyID, "")
	e.settings = store.RequestTypeSettings{OrgID: org.ID, Enabled: true, Model: "dec/m", PayKeyID: e.payKeyID, Share: 100,
		KeyIDs: []string{e.keyID}, DailyCapNanoUSD: 1_000_000_000, Answers: ask.DefaultAnswers()}
	get(st.PutRequestTypeSettings(ctx, e.settings))
	e.snaps = &holder{}
	e.rebuild()
	log := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.w = New(Options{Store: st, Snapshots: e.snaps, Logger: log})
	e.gw = dataplane.New(dataplane.Deps{Snapshots: e.snaps, Providers: provider.Default(), Usage: e.events,
		Admitter: policy.NewAdmitter(policy.AdmitterOptions{}), Logger: log, Labeller: e.w,
		Options: dataplane.Options{Guard: get(netguard.New("127.0.0.1"))}})
	e.w.SetGateway(e.gw)
	e.srv = httptest.NewServer(e.gw.Handler())
	t.Cleanup(e.srv.Close)
	return e
}

// policy gives a key every limit, plus extra fields.
func (e *env) policy(keyID, extra string) {
	e.t.Helper()
	body := limits
	if extra != "" {
		body += "," + extra
	}
	get(e.st.UpsertPolicy(context.Background(), store.ScopeKey, keyID, json.RawMessage(body+"}")))
}

// reload applies the settings and publishes a snapshot.
func (e *env) reload() {
	e.t.Helper()
	get(e.st.PutRequestTypeSettings(e.t.Context(), e.settings))
	e.rebuild()
}

// rebuild publishes a snapshot of what the store holds.
func (e *env) rebuild() {
	e.t.Helper()
	e.snaps.p.Store(get(snapshot.Build(context.Background(), e.st, e.cipher, 1, time.Now())))
}

type holder struct {
	p atomic.Pointer[snapshot.Snapshot]
}

func (h *holder) Current() *snapshot.Snapshot { return h.p.Load() }

// send posts a chat request as the app key and returns its usage event.
func (e *env) send(body string) telemetry.Event {
	e.t.Helper()
	req := get(http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.srv.URL+"/v1/chat/completions", strings.NewReader(body)))
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp := get(http.DefaultClient.Do(req)) //nolint:bodyclose // closed below
	defer func() { _ = resp.Body.Close() }()
	raw := get(io.ReadAll(resp.Body))
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("chat = %d %s", resp.StatusCode, raw)
	}
	return e.event()
}

func (e *env) event() telemetry.Event {
	e.t.Helper()
	select {
	case v := <-e.events.ch:
		return v
	case <-time.After(10 * time.Second):
		e.t.Fatal("no usage event")
		return telemetry.Event{}
	}
}

// drain labels everything waiting, as a worker would.
func (e *env) drain() {
	for {
		select {
		case s := <-e.w.queue:
			e.w.handle(e.t.Context(), s)
		default:
			return
		}
	}
}

// waitQueued waits for n samples: the offer follows the reply.
func (e *env) waitQueued(n int) {
	e.t.Helper()
	e.srv.Close() // waits for the handlers
	if len(e.w.queue) != n {
		e.t.Fatalf("queued %d, want %d", len(e.w.queue), n)
	}
}

func (e *env) labels() []store.RequestLabel {
	e.t.Helper()
	return get(e.st.ListRequestLabels(e.t.Context(), e.orgID, time.Time{}, "", time.Now().Add(time.Hour), 1000))
}

func (e *env) spent() int64 {
	e.t.Helper()
	return get(e.st.GetRequestTypeSpend(e.t.Context(), e.orgID, time.Now().UTC().Format(time.DateOnly)))
}

func chat(content string) string {
	b, _ := json.Marshal(map[string]any{"model": "chat/m", "messages": []map[string]string{{"role": "user", "content": content}}})
	return string(b)
}
