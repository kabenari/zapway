package anthropic

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
)

func TestInitValidation(t *testing.T) {
	tests := []struct {
		name     string
		base     string
		mode     string
		settings string
		wantBase string
		want     settings // checked when the case is valid
		invalid  bool
	}{
		{name: "default base url", wantBase: "https://api.anthropic.com", want: settings{Version: "2023-06-01", DefaultMaxTokens: 4096}},
		{name: "default base url with explicit mode", mode: "api_key", wantBase: "https://api.anthropic.com", want: settings{Version: "2023-06-01", DefaultMaxTokens: 4096}},
		{name: "trailing slash trimmed", base: "http://127.0.0.1:9/proxy/", wantBase: "http://127.0.0.1:9/proxy", want: settings{Version: "2023-06-01", DefaultMaxTokens: 4096}},
		{name: "settings null", settings: `null`, wantBase: "https://api.anthropic.com", want: settings{Version: "2023-06-01", DefaultMaxTokens: 4096}},
		{
			name:     "settings applied",
			settings: `{"anthropic_version":"2024-01-01","anthropic_beta":"a,b","default_max_tokens":1000}`,
			wantBase: "https://api.anthropic.com",
			want:     settings{Version: "2024-01-01", Beta: "a,b", DefaultMaxTokens: 1000},
		},
		{
			name:     "default_max_tokens as numeric string",
			settings: `{"default_max_tokens":"2048"}`,
			wantBase: "https://api.anthropic.com",
			want:     settings{Version: "2023-06-01", DefaultMaxTokens: 2048},
		},
		{
			name:     "empty version keeps default",
			settings: `{"anthropic_version":""}`,
			wantBase: "https://api.anthropic.com",
			want:     settings{Version: "2023-06-01", DefaultMaxTokens: 4096},
		},

		{name: "bad base url: relative", base: "/v1", invalid: true},
		{name: "bad base url: no host", base: "https://", invalid: true},
		{name: "bad base url: scheme", base: "ftp://host", invalid: true},
		{name: "bad base url: userinfo", base: "https://u:p@host", invalid: true}, //nolint:gosec // G101 false positive: a fixed URL that must be rejected, not a credential
		{name: "bad base url: query", base: "https://host/?k=1", invalid: true},
		{name: "bad base url: empty query marker", base: "https://host/?", invalid: true},
		{name: "bad base url: fragment", base: "https://host/#f", invalid: true},
		{name: "unknown auth mode", mode: "oauth", invalid: true},
		{name: "unknown setting", settings: `{"nope":"x"}`, invalid: true},
		{name: "secret field is not a setting", settings: `{"api_key":"abc"}`, invalid: true},
		{name: "settings not an object", settings: `[1]`, invalid: true},
		{name: "wrong setting type: version", settings: `{"anthropic_version":5}`, invalid: true},
		{name: "wrong setting type: beta", settings: `{"anthropic_beta":true}`, invalid: true},
		{name: "wrong setting type: default_max_tokens", settings: `{"default_max_tokens":{"n":1}}`, invalid: true},
		{name: "wrong setting type: non-numeric string", settings: `{"default_max_tokens":"lots"}`, invalid: true},
		{name: "wrong setting type: fraction", settings: `{"default_max_tokens":1.5}`, invalid: true},
		{name: "default_max_tokens below 1: zero", settings: `{"default_max_tokens":0}`, invalid: true},
		{name: "default_max_tokens below 1: negative", settings: `{"default_max_tokens":-5}`, invalid: true},
		{name: "default_max_tokens below 1: zero string", settings: `{"default_max_tokens":"0"}`, invalid: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := New().(*Adapter)
			cfg := provider.Config{Slug: "t", BaseURL: tc.base, AuthMode: tc.mode}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			err := a.Init(cfg, pool())
			if tc.invalid {
				if !errors.Is(err, provider.ErrInvalidConfig) {
					t.Fatalf("Init error = %v, want ErrInvalidConfig", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Init: %v", err)
			}
			if a.baseURL != tc.wantBase {
				t.Errorf("baseURL = %q, want %q", a.baseURL, tc.wantBase)
			}
			if a.settings != tc.want {
				t.Errorf("settings = %+v, want %+v", a.settings, tc.want)
			}
		})
	}
}
