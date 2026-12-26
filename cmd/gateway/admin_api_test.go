package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/provider"
)

// TestGatewayServesAdminAPI checks the wiring: the admin listener built by
// newGateway serves the REST API with the store, hasher and sessions it was
// given, and keeps serving the probes.
func TestGatewayServesAdminAPI(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	hasher := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	if _, err := admin.Bootstrap(ctx, st, hasher, admin.BootstrapOptions{Email: "a@example.com", Password: secrets.NewSecret(testAdminPassword)}); err != nil {
		t.Fatal(err)
	}
	mgr := snapshot.NewManager(st, nil, snapshot.Options{})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)

	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(),
		dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default()},
		admin.Deps{Store: st, Providers: provider.Default(), Hasher: hasher})
	if err := g.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.shutdown(ctx) })
	base := "http://" + g.adminAddr()

	call := func(method, path, token, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		r, err := http.NewRequestWithContext(ctx, method, base+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, _ := call("GET", "/readyz", "", ""); code != 200 {
		t.Errorf("readyz = %d", code)
	}
	if code, _ := call("GET", "/api/v1/keys", "", ""); code != 401 {
		t.Errorf("keys without a session = %d, want 401", code)
	}
	code, body := call("POST", "/api/v1/auth/login", "", `{"email":"a@example.com","password":"`+testAdminPassword+`"}`)
	if code != 200 {
		t.Fatalf("login = %d %s", code, body)
	}
	token := body[strings.Index(body, "zws_"):]
	token = token[:strings.IndexByte(token, '"')]
	if code, body := call("POST", "/api/v1/keys", token, `{"name":"wired","allowed_models":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true,"expires_at":null}`); code != 201 || !strings.Contains(body, `"key":"gw-`) {
		t.Errorf("create key = %d %s", code, body)
	}
}
