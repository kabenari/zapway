package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/provider"
)

// TestGatewayServesUI checks that the admin listener built by newGateway serves
// the embedded UI and that the data plane does not. With ZW_REQUIRE_UI=1 only
// the built state passes.
func TestGatewayServesUI(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	mgr := snapshot.NewManager(st, nil, snapshot.Options{})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)

	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(),
		dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default()},
		admin.Deps{Store: st, Providers: provider.Default(), Hasher: auth.NewHasher(auth.HasherOptions{Iterations: 1_000})})
	if err := g.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.shutdown(ctx) })

	get := func(addr, path string) (int, string, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}

	code, ct, body := get(g.adminAddr(), "/")
	switch code {
	case http.StatusServiceUnavailable:
		if os.Getenv("ZW_REQUIRE_UI") == "1" {
			t.Fatal("ZW_REQUIRE_UI=1 but the UI is not built into this binary: run make ui")
		}
		if !strings.Contains(body, "make build-ui") {
			t.Errorf("unbuilt notice missing: %q", body)
		}
		t.Log("admin / state: NOT built (503 notice)")
	case http.StatusOK:
		t.Logf("admin / state: built (200 %s)", ct)
		if !strings.Contains(ct, "text/html") || !strings.Contains(body, `<div id="root">`) {
			t.Errorf("admin / = %q %q", ct, body)
		}
	default:
		t.Errorf("admin / = %d", code)
	}
	if code, _, _ := get(g.adminAddr(), "/healthz"); code != http.StatusOK {
		t.Errorf("admin /healthz = %d", code)
	}
	if code, ct, _ := get(g.dataAddr(), "/"); code != http.StatusNotFound || strings.Contains(ct, "text/html") {
		t.Errorf("data plane / = %d %q, want 404 and not HTML", code, ct)
	}
	if code, _, _ := get(g.adminAddr(), "/api/v1/keys"); code != http.StatusUnauthorized {
		t.Errorf("admin keys without a session = %d, want 401", code)
	}
}
