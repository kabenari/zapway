package azurefoundry

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// liveTimeout bounds each live call. It is a failsafe, never a synchroniser.
const liveTimeout = 120 * time.Second

// liveProvider builds the adapter through the default registry. It never logs
// or prints a credential. secret is empty for managed identity.
func liveProvider(t *testing.T, endpoint, mode, secret string, settings map[string]string) provider.Provider {
	t.Helper()
	p, err := provider.Default().New("azure-foundry")
	if err != nil {
		t.Fatalf("New(azure-foundry): %v", err)
	}
	raw, _ := json.Marshal(settings)
	pool := provider.StaticPool()
	if secret != "" {
		pool = provider.StaticPool(provider.Credential{ID: "live", Secret: secrets.NewSecret(secret)})
	}
	cfg := provider.Config{Slug: "live-azure-foundry", BaseURL: endpoint, AuthMode: mode, Settings: raw}
	if err := p.Init(cfg, pool); err != nil {
		t.Fatalf("Init(%s): %v", mode, err)
	}
	return p
}

func liveRequest(model, prompt string) *canonical.ChatRequest {
	limit := 64
	return &canonical.ChatRequest{
		Model:     model,
		Messages:  []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(prompt)}},
		MaxTokens: &limit,
	}
}

// TestLiveAzureFoundry runs the adapter against a real Azure AI Foundry
// endpoint. It is not part of `make test` or `make conformance`: it skips
// unless ZW_LIVE_AZURE_FOUNDRY=1, reads AZURE_FOUNDRY_ENDPOINT (the inference
// base URL, including any /models prefix), AZURE_FOUNDRY_API_KEY,
// AZURE_FOUNDRY_MODEL and optionally AZURE_FOUNDRY_API_VERSION and
// AZURE_FOUNDRY_KEY_HEADER (api-key or bearer), and uses synthetic prompts
// only. A SKIP is not verification.
//
// The entra_client_secret subtest also needs AZURE_TENANT_ID, AZURE_CLIENT_ID
// and AZURE_CLIENT_SECRET; the entra_managed_identity subtest needs
// ZW_LIVE_AZURE_MI=1 and an Azure host.
func TestLiveAzureFoundry(t *testing.T) {
	if os.Getenv("ZW_LIVE_AZURE_FOUNDRY") != "1" {
		t.Skip("live Azure AI Foundry check is opt-in: set ZW_LIVE_AZURE_FOUNDRY=1 with AZURE_FOUNDRY_ENDPOINT, AZURE_FOUNDRY_API_KEY and AZURE_FOUNDRY_MODEL; see docs/guidelines/providers.md")
	}
	endpoint := os.Getenv("AZURE_FOUNDRY_ENDPOINT")
	key := os.Getenv("AZURE_FOUNDRY_API_KEY")
	model := os.Getenv("AZURE_FOUNDRY_MODEL")
	if endpoint == "" || key == "" || model == "" {
		t.Fatal("ZW_LIVE_AZURE_FOUNDRY=1 needs AZURE_FOUNDRY_ENDPOINT, AZURE_FOUNDRY_API_KEY and AZURE_FOUNDRY_MODEL")
	}
	common := map[string]string{}
	if v := os.Getenv("AZURE_FOUNDRY_API_VERSION"); v != "" {
		common["api_version"] = v
	}
	keySettings := maps.Clone(common)
	if v := os.Getenv("AZURE_FOUNDRY_KEY_HEADER"); v != "" {
		keySettings["key_header"] = v
	}
	p := liveProvider(t, endpoint, "api_key", key, keySettings)

	t.Run("api_key", func(t *testing.T) { liveSuite(t, p, model) })

	t.Run("bad_key", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		bad := liveProvider(t, endpoint, "api_key", "zapway-deliberately-invalid-key", keySettings)
		_, err := bad.Chat(ctx, liveRequest(model, "Hello."))
		var ge *gwerr.Error
		if !errors.As(err, &ge) {
			t.Fatalf("error = %v, want *gwerr.Error", err)
		}
		if ge.Kind != gwerr.KindAuth || ge.Status != 401 {
			t.Errorf("kind=%q status=%d, want auth 401", ge.Kind, ge.Status)
		}
	})

	t.Run("entra_client_secret", func(t *testing.T) {
		tenant, client, secret := os.Getenv("AZURE_TENANT_ID"), os.Getenv("AZURE_CLIENT_ID"), os.Getenv("AZURE_CLIENT_SECRET")
		if tenant == "" || client == "" || secret == "" {
			t.Skip("set AZURE_TENANT_ID, AZURE_CLIENT_ID and AZURE_CLIENT_SECRET to run this subtest")
		}
		s := map[string]string{"tenant_id": tenant, "client_id": client}
		maps.Copy(s, common)
		liveSuite(t, liveProvider(t, endpoint, "entra_client_secret", secret, s), model)
	})

	t.Run("entra_managed_identity", func(t *testing.T) {
		if os.Getenv("ZW_LIVE_AZURE_MI") != "1" {
			t.Skip("set ZW_LIVE_AZURE_MI=1 on an Azure host with a managed identity to run this subtest")
		}
		s := maps.Clone(common)
		if v := os.Getenv("AZURE_MI_CLIENT_ID"); v != "" {
			s["client_id"] = v
		}
		liveSuite(t, liveProvider(t, endpoint, "entra_managed_identity", "", s), model)
	})
}

// liveSuite runs chat, stream, tools and cancel against p.
func liveSuite(t *testing.T, p provider.Provider, model string) {
	t.Helper()

	t.Run("chat", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		resp, err := p.Chat(ctx, liveRequest(model, "Reply with the single word: ready."))
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if len(resp.Choices) == 0 || strings.TrimSpace(resp.Choices[0].Message.Content.Text()) == "" {
			t.Errorf("empty chat text")
		}
		if resp.Usage == nil || resp.Usage.TotalTokens <= 0 {
			t.Errorf("usage = %+v, want total tokens > 0", resp.Usage)
		}
	})

	t.Run("stream", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		s, err := p.ChatStream(ctx, liveRequest(model, "Count from one to three."))
		if err != nil {
			t.Fatalf("ChatStream: %v", err)
		}
		defer func() { _ = s.Close() }()
		resp, err := canonical.Collect(ctx, s)
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if len(resp.Choices) == 0 || strings.TrimSpace(resp.Choices[0].Message.Content.Text()) == "" {
			t.Fatal("empty stream text")
		}
		if resp.Choices[0].FinishReason == "" {
			t.Error("no finish reason")
		}
		// Whether a Foundry endpoint streams usage is one of the things this
		// live check is for; set stream_usage=false if it rejects the option.
		if resp.Usage == nil || resp.Usage.PromptTokens <= 0 || resp.Usage.CompletionTokens <= 0 {
			t.Errorf("usage = %+v, want prompt and completion tokens > 0", resp.Usage)
		}
	})

	t.Run("tools", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		req := liveRequest(model, "What is the weather in Paris? Use the tool.")
		req.MaxTokens = nil
		req.Tools = []canonical.Tool{{Type: "function", Function: canonical.ToolFunction{
			Name:        "get_weather",
			Description: "Get the weather for a city",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}}}
		req.ToolChoice = json.RawMessage(`{"type":"function","function":{"name":"get_weather"}}`)
		resp, err := p.Chat(ctx, req)
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if len(resp.Choices) == 0 || len(resp.Choices[0].Message.ToolCalls) == 0 {
			t.Fatalf("no tool call in reply")
		}
		call := resp.Choices[0].Message.ToolCalls[0]
		if call.Function.Name != "get_weather" || !json.Valid([]byte(call.Function.Arguments)) {
			t.Errorf("tool call = %q with arguments valid=%v", call.Function.Name, json.Valid([]byte(call.Function.Arguments)))
		}
	})

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		req := liveRequest(model, "Write a long story about a lighthouse.")
		limit := 512
		req.MaxTokens = &limit
		s, err := p.ChatStream(ctx, req)
		if err != nil {
			t.Fatalf("ChatStream: %v", err)
		}
		defer func() { _ = s.Close() }()
		if _, err := s.Next(ctx); err != nil {
			t.Fatalf("first event: %v", err)
		}
		cancel()
		done := make(chan error, 1)
		go func() {
			for {
				if _, err := s.Next(ctx); err != nil {
					done <- err
					return
				}
			}
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error after cancel = %v, want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("stream did not stop promptly after cancel")
		}
	})
}
