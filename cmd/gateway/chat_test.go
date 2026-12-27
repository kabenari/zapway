package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// fakeOpenAI answers both stream and non-stream chat requests.
func fakeOpenAI(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if strings.Contains(string(body), `"stream":true`) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, f := range []string{
			`{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`,
			`{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`,
			`[DONE]`,
		} {
			_, _ = io.WriteString(w, "data: "+f+"\n\n")
			w.(http.Flusher).Flush()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
}

func postChat(t *testing.T, addr, key, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// seedGatewayStore opens a temp SQLite store seeded with one org, an
// "ollama" provider pointing at upstream, one model and one virtual key. It
// returns the store, the generated key and the stored key's id.
func seedGatewayStore(t testing.TB, upstream string) (*sqlite.Store, secrets.GeneratedKey, string) {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	prov, err := st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: "ollama", Type: "openai-compatible", Name: "Ollama", BaseURL: upstream + "/v1", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateModel(ctx, store.Model{ProviderID: prov.ID, Name: "llama3.2", UpstreamID: "llama3.2", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	gk, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	vk, err := st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: "k", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	if err != nil {
		t.Fatal(err)
	}
	allowUnlimited(t, st, vk.ID)
	return st, gk, vk.ID
}

// unlimitedKey is a key policy stating every limit as unlimited. A key without
// stated limits is refused.
const unlimitedKey = `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`

func allowUnlimited(t testing.TB, st store.Store, keyID string) {
	t.Helper()
	if _, err := st.UpsertPolicy(t.Context(), store.ScopeKey, keyID, json.RawMessage(unlimitedKey)); err != nil {
		t.Fatal(err)
	}
}

// TestGatewayServesChat runs the real data-plane handler behind newGateway
// with a seeded store, a real snapshot manager and a fake upstream.
func TestGatewayServesChat(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)

	ctx := t.Context()
	st, gk, _ := seedGatewayStore(t, up.URL)

	mgr := snapshot.NewManager(st, nil, snapshot.Options{})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)

	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
		Snapshots: mgr.Holder(),
		Providers: provider.Default(),
	}, admin.Deps{})
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	key := gk.Plaintext.Reveal()
	const reqBody = `{"model":"ollama/llama3.2","messages":[{"role":"user","content":"hi"}]`

	if code, body := postChat(t, g.dataAddr(), key, reqBody+`}`); code != 200 || !strings.Contains(body, `"total_tokens":4`) || !strings.Contains(body, `"model":"ollama/llama3.2"`) {
		t.Errorf("non-stream = %d %s", code, body)
	}
	if code, body := postChat(t, g.dataAddr(), key, reqBody+`,"stream":true}`); code != 200 || !strings.Contains(body, "data: [DONE]") {
		t.Errorf("stream = %d %s", code, body)
	}
	if code, _ := postChat(t, g.dataAddr(), "", reqBody+`}`); code != http.StatusUnauthorized {
		t.Errorf("no key = %d, want 401", code)
	}
	if err := g.shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

// TestGatewayRecordsUsageRollups runs requests through the real handler wired
// to a real telemetry.Pipeline on the same store, then shuts down in the
// production order (listeners first, pipeline second) and reads the rollups.
func TestGatewayRecordsUsageRollups(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)

	ctx := t.Context()
	st, gk, keyID := seedGatewayStore(t, up.URL)
	mgr := snapshot.NewManager(st, nil, snapshot.Options{})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)

	pipe := telemetry.New(st, telemetry.Options{})
	pipe.Start(context.Background())
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
		Snapshots: mgr.Holder(),
		Providers: provider.Default(),
		Usage:     pipe,
	}, admin.Deps{})
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	key := gk.Plaintext.Reveal()
	const reqBody = `{"model":"ollama/llama3.2","messages":[{"role":"user","content":"hi"}]`
	if code, body := postChat(t, g.dataAddr(), key, reqBody+`}`); code != 200 {
		t.Fatalf("non-stream = %d %s", code, body)
	}
	if code, body := postChat(t, g.dataAddr(), key, reqBody+`,"stream":true}`); code != 200 {
		t.Fatalf("stream = %d %s", code, body)
	}
	if code, _ := postChat(t, g.dataAddr(), "bad-key", reqBody+`}`); code != http.StatusUnauthorized {
		t.Fatalf("bad key = %d, want 401", code)
	}

	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := g.shutdown(sctx); err != nil {
		t.Fatalf("gateway shutdown: %v", err)
	}
	if err := pipe.Shutdown(sctx); err != nil {
		t.Fatalf("pipeline shutdown: %v", err)
	}

	rows, err := st.ListUsageRollups(ctx, store.RollupFilter{Granularity: store.GranularityMinute})
	if err != nil {
		t.Fatal(err)
	}
	var ok, denied *store.UsageRollup
	for i, r := range rows {
		switch {
		case r.KeyID == keyID && r.Provider == "ollama" && r.Status == 200 && r.Tag == "":
			ok = &rows[i]
		case r.KeyID == "" && r.Status == http.StatusUnauthorized && r.Tag == "":
			denied = &rows[i]
		}
	}
	if ok == nil {
		t.Fatalf("no minute row for the key and provider with status 200 in %+v", rows)
	}
	if ok.Requests != 2 || ok.InputTokens <= 0 || ok.OutputTokens <= 0 {
		t.Errorf("row = requests %d, in %d, out %d, want 2 requests and tokens > 0", ok.Requests, ok.InputTokens, ok.OutputTokens)
	}
	if denied == nil || denied.Requests != 1 {
		t.Errorf("401 row = %+v, want one request with key_id empty", denied)
	}
}
