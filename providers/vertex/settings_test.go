package vertex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/oauth2/google"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

func TestManifestParses(t *testing.T) {
	m := New().Manifest()
	if m.ID != "vertex" {
		t.Fatalf("id = %q", m.ID)
	}
	if len(m.AuthModes) != 3 {
		t.Fatalf("auth modes = %d, want 3", len(m.AuthModes))
	}
	if got := m.AuthModes[0].ID; got != modeKey {
		t.Errorf("first (default) mode = %q, want %q", got, modeKey)
	}
	for i, want := range []string{modeKey, modeADC, modeImpersonation} {
		if m.AuthModes[i].ID != want {
			t.Errorf("mode %d = %q, want %q", i, m.AuthModes[i].ID, want)
		}
	}
	secrets := func(mode provider.AuthMode) (names []string) {
		for _, f := range mode.Fields {
			if f.Secret {
				names = append(names, f.Name)
			}
		}
		return names
	}
	if got := secrets(m.AuthModes[0]); len(got) != 1 || got[0] != "service_account_json" {
		t.Errorf("key mode secret fields = %v, want [service_account_json]", got)
	}
	for _, mode := range m.AuthModes[1:] {
		if got := secrets(mode); len(got) != 0 {
			t.Errorf("mode %q has secret fields %v, want none", mode.ID, got)
		}
	}
	for _, c := range []provider.Capability{"chat", "stream", "messages"} {
		if !m.Supports(c) {
			t.Errorf("capability %q missing", c)
		}
	}
}

func TestInitSettings(t *testing.T) {
	tests := []struct {
		name, mode, settings, base string
	}{
		{"missing project", modeKey, `{"region":"us-central1"}`, ""},
		{"malformed project", modeKey, `{"project_id":"Bad_Project","region":"us-central1"}`, ""},
		{"missing region", modeKey, `{"project_id":"zw-test-project"}`, ""},
		{"malformed region", modeKey, `{"project_id":"zw-test-project","region":"us central"}`, ""},
		{"unknown setting", modeADC, `{"project_id":"zw-test-project","region":"us-central1","bogus":"x"}`, ""},
		{"secret field name in settings", modeKey, `{"project_id":"zw-test-project","region":"us-central1","service_account_json":"{}"}`, ""},
		{"bad target service account", modeImpersonation, `{"project_id":"zw-test-project","region":"us-central1","target_service_account":"someone@example.com"}`, ""},
		{"missing target service account", modeImpersonation, testSettings, ""},
		{"target setting on another mode", modeADC, impersonateSet, ""},
		{"api_version outside options", modeADC, `{"project_id":"zw-test-project","region":"us-central1","api_version":"v2"}`, ""},
		{"settings not an object", modeADC, `[]`, ""},
		{"non-string setting", modeADC, `{"project_id":5,"region":"us-central1"}`, ""},
		{"http remote base url", modeADC, testSettings, "http://example.com"},
		{"base url with userinfo", modeADC, testSettings, "https://user:pw@example.com"},
		{"base url with query", modeADC, testSettings, "https://example.com/?a=b"},
		{"unknown auth mode", "nope", testSettings, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := New().(*Adapter)
			err := a.Init(provider.Config{AuthMode: tc.mode, Settings: json.RawMessage(tc.settings), BaseURL: tc.base}, emptyPool())
			if !errors.Is(err, provider.ErrInvalidConfig) {
				t.Errorf("Init error = %v, want ErrInvalidConfig", err)
			}
		})
	}

	ok := []struct {
		name, mode, settings, base, wantBase string
	}{
		{"regional host", modeADC, testSettings, "", "https://us-central1-aiplatform.googleapis.com"},
		{"global host", modeADC, `{"project_id":"zw-test-project","region":"global"}`, "", "https://aiplatform.googleapis.com"},
		{"loopback http", modeADC, testSettings, "http://127.0.0.1:1234/", "http://127.0.0.1:1234"},
		{"v1beta1 and impersonation", modeImpersonation, `{"project_id":"zw-test-project","region":"europe-west4","api_version":"v1beta1","target_service_account":"` + targetEmail + `"}`, "", "https://europe-west4-aiplatform.googleapis.com"},
	}
	for _, tc := range ok {
		t.Run(tc.name, func(t *testing.T) {
			a := New().(*Adapter)
			if err := a.Init(provider.Config{AuthMode: tc.mode, Settings: json.RawMessage(tc.settings), BaseURL: tc.base}, emptyPool()); err != nil {
				t.Fatalf("Init: %v", err)
			}
			if a.base != tc.wantBase {
				t.Errorf("base = %q, want %q", a.base, tc.wantBase)
			}
		})
	}
}

// TestInitMakesNoNetworkCall: every fake Google endpoint sees zero requests
// after Init, in each mode.
func TestInitMakesNoNetworkCall(t *testing.T) {
	for mode, settingsJSON := range map[string]string{modeKey: testSettings, modeADC: testSettings, modeImpersonation: impersonateSet} {
		t.Run(mode, func(t *testing.T) {
			loads := 0
			r := newRig(t, mode, settingsJSON, nil, WithADCLoader(func(context.Context, ...string) (*google.Credentials, error) {
				loads++
				return adcCreds(adcSAJSON(), fakeADCToken), nil
			}))
			if tok, iam, info, meta := r.g.counts(); tok+iam+info+meta != 0 {
				t.Errorf("fake Google saw requests after Init: token=%d iam=%d info=%d meta=%d", tok, iam, info, meta)
			}
			if loads != 0 {
				t.Errorf("ADC loader ran %d times during Init", loads)
			}
		})
	}
}

func TestServiceAccountKeyParsing(t *testing.T) {
	withField := func(k, v string) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(keyJSON()), &m)
		m[k] = v
		b, _ := json.Marshal(m)
		return string(b)
	}
	without := func(k string) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(keyJSON()), &m)
		delete(m, k)
		b, _ := json.Marshal(m)
		return string(b)
	}
	bad := map[string]string{
		"external_account":     withField("type", "external_account"),
		"authorized_user":      withField("type", "authorized_user"),
		"non-google token_uri": withField("token_uri", "https://evil.example.com/token"),
		"missing client_email": without("client_email"),
		"missing private_key":  without("private_key"),
		"not json":             "not json at all",
		"unknown shape":        `{"hello":"world"}`,
		"bad private key":      withField("private_key", "-----BEGIN PRIVATE KEY-----\nnope\n-----END PRIVATE KEY-----\n"),
		"empty":                "",
	}
	for name, secret := range bad {
		t.Run(name, func(t *testing.T) {
			_, err := parseKey(secret, "")
			var ge *gwerr.Error
			if !errors.As(err, &ge) || ge.Kind != gwerr.KindAuth || ge.Code != "invalid_credential" {
				t.Fatalf("err = %v, want auth/invalid_credential", err)
			}
			for _, leak := range []string{"PRIVATE KEY", keyEmail, keyID, "evil.example.com"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error text leaks %q: %s", leak, err)
				}
			}
		})
	}

	t.Run("valid key", func(t *testing.T) {
		blob, err := parseKey(keyJSON(), "")
		if err != nil {
			t.Fatalf("parseKey: %v", err)
		}
		if blob.cfg.TokenURL != googleTokenURI {
			t.Errorf("token url = %q", blob.cfg.TokenURL)
		}
		if blob.cfg.Email != keyEmail {
			t.Errorf("email = %q", blob.cfg.Email)
		}
	})
	t.Run("token url override for tests", func(t *testing.T) {
		blob, err := parseKey(withField("token_uri", "http://127.0.0.1:1/token"), "http://127.0.0.1:1/token")
		if err != nil || blob.cfg.TokenURL != "http://127.0.0.1:1/token" {
			t.Errorf("override: blob=%v err=%v", blob.cfg, err)
		}
	})

	t.Run("keyBlob redacts itself", func(t *testing.T) {
		blob, _ := parseKey(keyJSON(), "")
		for _, got := range []string{
			fmt.Sprint(blob), fmt.Sprintf("%v", blob), fmt.Sprintf("%+v", blob), fmt.Sprintf("%#v", blob), fmt.Sprintf("%s", blob), //nolint:staticcheck // every verb is the point
			blob.LogValue().String(), slog.AnyValue(blob).Resolve().String(),
		} {
			if got != redacted {
				t.Errorf("formatted keyBlob = %q, want %q", got, redacted)
			}
		}
	})
}

func TestMaskKeyID(t *testing.T) {
	if got := maskKeyID(keyID); got != "0123…4567" {
		t.Errorf("maskKeyID = %q", got)
	}
	if got := maskKeyID("abc"); got != "***" {
		t.Errorf("short id = %q", got)
	}
}

func TestEndpointPaths(t *testing.T) {
	s := settings{ProjectID: testProject, Region: testRegion, APIVersion: "v1beta1"}
	tests := []struct{ model, op, want string }{
		{"gemini-2.5-flash", "generateContent", "/v1beta1/projects/zw-test-project/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent"},
		{"gemini-2.5-flash", "streamGenerateContent", "/v1beta1/projects/zw-test-project/locations/us-central1/publishers/google/models/gemini-2.5-flash:streamGenerateContent"},
		{"claude-sonnet-4-5@20250929", "rawPredict", "/v1/projects/zw-test-project/locations/us-central1/publishers/anthropic/models/claude-sonnet-4-5@20250929:rawPredict"},
		{"claude-sonnet-4-5@20250929", "streamRawPredict", "/v1/projects/zw-test-project/locations/us-central1/publishers/anthropic/models/claude-sonnet-4-5@20250929:streamRawPredict"},
		{"anthropic/claude-x", "rawPredict", "/v1/projects/zw-test-project/locations/us-central1/publishers/anthropic/models/claude-x:rawPredict"},
		{"google/some-model", "generateContent", "/v1beta1/projects/zw-test-project/locations/us-central1/publishers/google/models/some-model:generateContent"},
		{"google/claude-looking", "generateContent", "/v1beta1/projects/zw-test-project/locations/us-central1/publishers/google/models/claude-looking:generateContent"},
		{"model with space", "generateContent", "/v1beta1/projects/zw-test-project/locations/us-central1/publishers/google/models/model%20with%20space:generateContent"},
	}
	for _, tc := range tests {
		rt, err := resolveModel(tc.model)
		if err != nil {
			t.Errorf("resolveModel(%q): %v", tc.model, err)
			continue
		}
		if got := rt.path(s, tc.op); got != tc.want {
			t.Errorf("path(%q, %s) = %s, want %s", tc.model, tc.op, got, tc.want)
		}
	}

	// Regional and global hosts.
	if got := defaultHost("us-east5"); got != "https://us-east5-aiplatform.googleapis.com" {
		t.Errorf("regional host = %q", got)
	}
	if got := defaultHost("global"); got != "https://aiplatform.googleapis.com" {
		t.Errorf("global host = %q", got)
	}

	for _, bad := range []string{"", "a/b/c/d", "gem:ini", "gem?ini", "gem#ini", "google/", "google/a:b", "anthropic/a?b"} {
		_, err := resolveModel(bad)
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest {
			t.Errorf("resolveModel(%q) err = %v, want bad_request", bad, err)
		}
	}
}

func TestPublisherSelection(t *testing.T) {
	for id, want := range map[string]string{
		"gemini-2.5-pro":            publisherGoogle,
		"gemini-test":               publisherGoogle,
		"some-bare-id":              publisherGoogle,
		"claude-haiku-4-5@20251001": publisherAnthropic,
		"anthropic/claude-x":        publisherAnthropic,
		"google/gemini-x":           publisherGoogle,
	} {
		rt, err := resolveModel(id)
		if err != nil || rt.publisher != want {
			t.Errorf("resolveModel(%q) = %q, %v; want %q", id, rt.publisher, err, want)
		}
	}
	for _, id := range []string{"meta/llama-3", "mistralai/mistral-large", "huggingface/meta-llama/Llama-3.1-8B"} {
		_, err := resolveModel(id)
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest || ge.Code != "unsupported_publisher" {
			t.Errorf("resolveModel(%q) err = %v, want bad_request/unsupported_publisher", id, err)
		}
	}
}
