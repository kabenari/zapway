package openai

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
)

func pool() provider.CredentialPool {
	return provider.StaticPool(provider.Credential{ID: "c1", Secret: secrets.NewSecret("unit-test-credential-value")})
}

func TestManifest(t *testing.T) {
	m := New().Manifest()
	if m.ID != "openai" || m.DefaultBaseURL != "https://api.openai.com/v1" || m.BaseURLRequired {
		t.Errorf("manifest = %+v", m)
	}
	for _, c := range []provider.Capability{provider.CapChat, provider.CapStream, provider.CapTools, provider.CapVision, provider.CapJSONSchema, provider.CapReasoning} {
		if !m.Supports(c) {
			t.Errorf("missing capability %q", c)
		}
	}
	if len(m.AuthModes) != 1 || m.AuthModes[0].ID != "api_key" {
		t.Errorf("auth modes = %+v", m.AuthModes)
	}
}

func TestInitUsesDefaultBaseURL(t *testing.T) {
	if err := New().Init(provider.Config{}, pool()); err != nil {
		t.Fatalf("Init with no base URL: %v", err)
	}
}

// capture serves one canned reply and records the request.
type capture struct {
	mu   sync.Mutex
	body []byte
	hdr  http.Header
}

func (c *capture) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.body, c.hdr = b, r.Header.Clone()
		c.mu.Unlock()
		_, _ = io.WriteString(w, `{"id":"x","model":"m","choices":[]}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSendsMaxCompletionTokens(t *testing.T) {
	var c capture
	srv := c.server(t)
	p := New()
	if err := p.Init(provider.Config{BaseURL: srv.URL}, pool()); err != nil {
		t.Fatal(err)
	}
	n := 12
	req := &canonical.ChatRequest{Model: "m", MaxTokens: &n, Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("hi")}}}
	if _, err := p.Chat(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(c.body, &wire); err != nil {
		t.Fatal(err)
	}
	if string(wire["max_completion_tokens"]) != "12" {
		t.Errorf("max_completion_tokens = %s", wire["max_completion_tokens"])
	}
	if _, ok := wire["max_tokens"]; ok {
		t.Error("max_tokens was sent")
	}
}

func TestOrganizationProjectSettings(t *testing.T) {
	var c capture
	srv := c.server(t)
	p := New()
	cfg := provider.Config{BaseURL: srv.URL, Settings: json.RawMessage(`{"organization":"org-x","project":"proj-y"}`)}
	if err := p.Init(cfg, pool()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Chat(t.Context(), &canonical.ChatRequest{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if c.hdr.Get("OpenAI-Organization") != "org-x" || c.hdr.Get("OpenAI-Project") != "proj-y" {
		t.Errorf("headers = %v", c.hdr)
	}

	// The override field of the generic type is not exposed on openai.
	if err := New().Init(provider.Config{Settings: json.RawMessage(`{"max_tokens_param":"max_tokens"}`)}, pool()); err == nil {
		t.Error("max_tokens_param must be rejected on openai")
	}
	if !slices.ContainsFunc(New().Manifest().AuthModes[0].Fields, func(f provider.Field) bool { return f.Name == "organization" && !f.Secret }) {
		t.Error("organization must be a non-secret manifest field")
	}
}
