package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// A request routed by type leaves no text, and no hash of it, in the database
// files, the logs, the audit log or the picks (WI-88).
func TestSmartRoutingStoresNoRequestText(t *testing.T) {
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/decisions") {
			_, _ = io.WriteString(w, `{"model":"dec","answers":[{"type":"choice","name":"difficulty","choice":"hard","confidence":0.9},{"type":"choice","name":"kind","choice":"chat","confidence":0.9}],"usage":{"input_tokens":5,"output_tokens":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","model":"one","choices":[{"index":0,"message":{"role":"assistant","content":"fine"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(llm.Close)

	ctx := t.Context()
	dir := t.TempDir()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(dir, "gw.db")})
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	must(t, err)
	cipher, err := secrets.NewCipher(mk)
	must(t, err)
	hasher := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	_, err = admin.Bootstrap(ctx, st, hasher, admin.BootstrapOptions{Email: "a@example.com", Password: secrets.NewSecret(testAdminPassword)})
	must(t, err)
	mgr := snapshot.NewManager(st, cipher, snapshot.Options{})
	must(t, mgr.Start(ctx))
	t.Cleanup(mgr.Stop)
	pipe := telemetry.New(st, telemetry.Options{})
	pipe.Start(context.Background())
	t.Cleanup(func() { _ = pipe.Shutdown(context.Background()) })

	logs := &safeBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), log,
		dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default(), Usage: pipe, Logger: log},
		admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(), Hasher: hasher, Logger: log})
	g.labels.Start(context.Background())
	must(t, g.start())
	t.Cleanup(func() { _ = g.shutdown(context.Background()) })

	var session string
	api := func(method, path string, body any, want int) (map[string]any, string) {
		t.Helper()
		var in []byte
		if body != nil {
			in, _ = json.Marshal(body)
		}
		r, err := http.NewRequestWithContext(ctx, method, "http://"+g.adminAddr()+"/api/v1"+path, bytes.NewReader(in))
		must(t, err)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.Header.Set("Authorization", "Bearer "+session)
		}
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, b, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(b, &out)
		return out, string(b)
	}
	type obj = map[string]any
	type list = []any
	login, _ := api("POST", "/auth/login", obj{"email": "a@example.com", "password": testAdminPassword}, 200)
	session = login["token"].(string)
	prov, _ := api("POST", "/providers", obj{"slug": "llm", "type": "openai", "base_url": llm.URL + "/v1"}, 201)
	api("POST", "/providers/"+prov["id"].(string)+"/credentials", obj{"secret": "sk-test-smart"}, 201)
	for _, name := range []string{"one", "dec"} {
		api("POST", "/models", obj{"provider_id": prov["id"], "name": name, "enabled": true,
			"pricing_override": obj{"input_per_mtok": 1, "output_per_mtok": 1}}, 201)
	}
	answers := func(a, b string) list {
		return list{obj{"value": a, "description": "d"}, obj{"value": b, "description": "d"}}
	}
	cfg, _ := api("POST", "/configs", obj{"name": "smart", "body": obj{
		"strategy": obj{"mode": "smart", "smart": obj{
			"decision": obj{"model": "llm/dec", "receivers": list{"llm"}}, "share": 100, "default": "small",
			"answers": obj{"difficulty": answers("simple", "hard"), "kinds": answers("chat", "code")},
			"table":   obj{"chat": obj{"hard": "big"}}}},
		"targets": list{obj{"name": "small", "model": "llm/one"}, obj{"name": "big", "model": "llm/one", "max_input_tokens": 1000}}}}, 201)
	key, _ := api("POST", "/keys", obj{"name": "k", "config_id": cfg["id"], "allowed_models": list{"*"},
		"rate_limits": obj{"rpm": 0, "tpm": 0}, "unlimited_budget": true, "expires_at": nil}, 201)

	const marker = "Canary zebra quilt seventeen"
	body := `{"model":"llm/one","messages":[{"role":"user","content":"` + marker + `"}]}`
	var header http.Header
	waitFor(t, func() bool {
		var code int
		code, header, _ = postChatHeader(t, g.dataAddr(), key["key"].(string), body)
		return code == http.StatusOK
	})
	if got := header.Get("x-gw-smart-route"); got != "big; labelled" {
		t.Fatalf("route = %q", got)
	}
	var picks string
	waitFor(t, func() bool {
		var out map[string]any
		out, picks = api("GET", "/request-types/picks", nil, 200)
		data, _ := out["data"].([]any)
		return len(data) > 0
	})
	must(t, pipe.Flush(ctx))
	_, audit := api("GET", "/audit", nil, 200)

	seen := map[string]string{"logs": logs.String(), "audit": audit, "picks": picks}
	files, err := filepath.Glob(filepath.Join(dir, "gw.db*"))
	must(t, err)
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // the test's own database
		must(t, err)
		seen[filepath.Base(f)] = string(b)
	}
	sum := sha256.Sum256([]byte(marker))
	for where, text := range seen {
		for _, secret := range []string{marker, hex.EncodeToString(sum[:]), string(sum[:])} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the request text or its hash", where)
			}
		}
	}
}
