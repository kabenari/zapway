package gemini

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
)

func TestInitValidation(t *testing.T) {
	const defaultBase = "https://generativelanguage.googleapis.com"

	valid := []struct {
		name        string
		base        string
		mode        string
		settings    string
		wantBase    string
		wantVersion string
	}{
		{"default base url", "", "api_key", "", defaultBase, "v1beta"},
		{"empty auth mode picks the first mode", "", "", "", defaultBase, "v1beta"},
		{"trailing slash trimmed", "http://127.0.0.1:9/", "api_key", "", "http://127.0.0.1:9", "v1beta"},
		{"base url with a path prefix", "http://127.0.0.1:9/proxy/", "api_key", "", "http://127.0.0.1:9/proxy", "v1beta"},
		{"api_version v1", "", "api_key", `{"api_version":"v1"}`, defaultBase, "v1"},
		{"api_version v1beta", "", "api_key", `{"api_version":"v1beta"}`, defaultBase, "v1beta"},
		{"null settings", "", "api_key", `null`, defaultBase, "v1beta"},
		{"empty object settings", "", "api_key", `{}`, defaultBase, "v1beta"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			a := New().(*Adapter)
			cfg := provider.Config{Slug: "g", BaseURL: tc.base, AuthMode: tc.mode}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			if err := a.Init(cfg, pool()); err != nil {
				t.Fatalf("Init: %v", err)
			}
			if a.baseURL != tc.wantBase {
				t.Errorf("baseURL = %q, want %q", a.baseURL, tc.wantBase)
			}
			if a.settings.APIVersion != tc.wantVersion {
				t.Errorf("api version = %q, want %q", a.settings.APIVersion, tc.wantVersion)
			}
		})
	}

	invalid := []struct {
		name     string
		base     string
		mode     string
		settings string
	}{
		{"relative base url", "/v1beta", "api_key", ""},
		{"scheme-less base url", "generativelanguage.googleapis.com", "api_key", ""},
		{"non-http scheme", "ftp://host", "api_key", ""},
		{"userinfo in base url", "http://u:p@host", "api_key", ""},
		{"query in base url", "http://host?x=1", "api_key", ""},
		{"empty query marker in base url", "http://host?", "api_key", ""},
		{"fragment in base url", "http://host#f", "api_key", ""},
		{"unknown auth mode", "", "oauth", ""},
		{"unknown setting", "", "api_key", `{"nope":"x"}`},
		{"secret field name in settings", "", "api_key", `{"api_key":"abc"}`},
		{"wrong setting type", "", "api_key", `{"api_version":3}`},
		{"select value outside options", "", "api_key", `{"api_version":"v2"}`},
		{"settings not an object", "", "api_key", `[1]`},
		{"settings a bare string", "", "api_key", `"v1"`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			a := New()
			cfg := provider.Config{BaseURL: tc.base, AuthMode: tc.mode}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			err := a.Init(cfg, pool())
			if !errors.Is(err, provider.ErrInvalidConfig) {
				t.Fatalf("Init error = %v, want ErrInvalidConfig", err)
			}
			if err != nil && containsSecret(err.Error()) {
				t.Errorf("error text leaks the credential: %v", err)
			}
		})
	}

	t.Run("Init makes no network call", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
		defer srv.Close()
		a := New()
		if err := a.Init(provider.Config{BaseURL: srv.URL, AuthMode: "api_key"}, pool()); err != nil {
			t.Fatal(err)
		}
		if n := hits.Load(); n != 0 {
			t.Errorf("Init made %d network calls", n)
		}
	})

	t.Run("caller client is copied and never follows redirects", func(t *testing.T) {
		caller := &http.Client{}
		a := New().(*Adapter)
		if err := a.Init(provider.Config{BaseURL: "http://127.0.0.1:9", AuthMode: "api_key", HTTPClient: caller}, pool()); err != nil {
			t.Fatal(err)
		}
		if caller.CheckRedirect != nil {
			t.Error("Init modified the caller's http.Client")
		}
		if a.client == caller || a.client.CheckRedirect == nil {
			t.Fatal("adapter must use its own client copy with CheckRedirect set")
		}
		if err := a.client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Errorf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
		}
	})
}
