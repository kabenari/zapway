package admin_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/netguard"
)

// recorder is an upstream that counts the Authorization headers it receives.
func recorder(t *testing.T) (url string, seen *atomic.Value) {
	t.Helper()
	seen = &atomic.Value{}
	seen.Store("")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	t.Cleanup(s.Close)
	return s.URL + "/v1", seen
}

func TestStoredKeyNeverSentToChangedHost(t *testing.T) {
	f := newFx(t)
	oldURL, _ := recorder(t)
	newURL, seen := recorder(t)
	id := f.must(f.do("POST", apiBase+"/providers", map[string]any{"slug": "p", "type": "openai-compatible", "base_url": oldURL}), 201)
	cred := f.must(f.do("POST", apiBase+"/providers/"+id+"/credentials", map[string]any{"secret": "sk-test-old"}), 201)
	second := f.must(f.do("POST", apiBase+"/providers/"+id+"/credentials", map[string]any{"secret": "sk-test-two", "enabled": false}), 201)

	for name, body := range map[string]map[string]any{
		"no credentials": {"base_url": newURL},
		"only one":       {"base_url": newURL, "credentials": []any{map[string]any{"id": cred, "secret": "sk-test-new"}}},
		"auth mode":      {"settings": map[string]any{"auth_mode": "none"}},
	} {
		if r := f.do("PATCH", apiBase+"/providers/"+id, body); r.Code != 409 || r.errCode(t) != "credentials_required" {
			t.Errorf("%s: %d %s, want 409 credentials_required", name, r.Code, r.Body)
		}
	}
	f.must(f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{}), 200)
	if got := seen.Load(); got != "" {
		t.Fatalf("the new host received %q", got)
	}

	// Same origin: no re-entry. New origin with every secret: only new ones go.
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"base_url": oldURL + "/sub"}), 200)
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"base_url": newURL, "credentials": []any{
		map[string]any{"id": cred, "secret": "sk-test-new"}, map[string]any{"id": second, "secret": "sk-test-new2"}, //nolint:gosec // G101: test values
	}}), 200)
	f.must(f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{}), 200)
	if got := seen.Load(); got != "Bearer sk-test-new" {
		t.Fatalf("the new host received %q", got)
	}
}

func TestBlockedProviderAddresses(t *testing.T) {
	g, err := netguard.New("ollama")
	if err != nil {
		t.Fatal(err)
	}
	f := newFx(t, func(d *admin.Deps, _ *fx) { d.Guard = g })
	for i, u := range []string{
		"http://169.254.169.254/v1", "http://metadata.google.internal/v1", "http://0.0.0.0/v1", "http://100.64.0.1/v1",
		"http://[::ffff:169.254.169.254]/v1", "http://[::ffff:8.8.8.8]/v1", "http://127.0.0.1:11434/v1", "http://localhost:11434/v1",
	} {
		r := f.do("POST", apiBase+"/providers", map[string]any{"slug": "p" + string(rune('a'+i)), "type": "openai-compatible", "base_url": u})
		if r.Code != 400 || r.errCode(t) != "invalid_provider_config" {
			t.Errorf("%s: %d %s", u, r.Code, r.Body)
		}
	}
	id := f.must(f.do("POST", apiBase+"/providers", map[string]any{"slug": "o", "type": "openai-compatible", "base_url": "http://ollama:11434/v1"}), 201)
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"base_url": "http://169.254.169.254/v1"}), 400)
}

func TestIdentityModesStayOnVendorHosts(t *testing.T) {
	f := newFx(t)
	settings := map[string]any{"auth_mode": "entra_managed_identity"}
	body := map[string]any{"slug": "az", "type": "azure-openai", "base_url": "https://evil.example.test", "settings": settings}
	if r := f.do("POST", apiBase+"/providers", body); r.Code != 400 || r.errCode(t) != "invalid_provider_config" {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	body["base_url"] = "https://r.openai.azure.com"
	id := f.must(f.do("POST", apiBase+"/providers", body), 201)
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"base_url": "https://evil.example.test"}), 400)

	// A row already stored with a foreign host is refused before any call, but
	// can still be disabled.
	row, err := f.st.GetProvider(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	row.BaseURL = "https://evil.example.test"
	if _, err := f.st.UpdateProvider(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	for _, r := range []resp{
		f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{}),
		f.do("GET", apiBase+"/providers/"+id+"/upstream-models", nil),
	} {
		if r.Code != 400 && r.Code != 404 && r.Code != 405 {
			t.Errorf("connect: %d %s", r.Code, r.Body)
		}
	}
	if r := f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{}); r.Code != 400 || r.errCode(t) != "invalid_provider_config" {
		t.Fatalf("test connection: %d %s", r.Code, r.Body)
	}
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"enabled": false}), 200)
	f.must(f.do("PATCH", apiBase+"/providers/"+id, map[string]any{"enabled": true}), 400)
}
