package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// liveTimeout bounds each live call. It is a failsafe, never a synchroniser.
const liveTimeout = 120 * time.Second

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// liveAdapter builds the generic adapter, through the default registry, against
// a real Ollama. It skips the test unless ZW_LIVE_OLLAMA=1.
func liveAdapter(t *testing.T) (p provider.Provider, model string) {
	t.Helper()
	if os.Getenv("ZW_LIVE_OLLAMA") != "1" {
		t.Skip("live Ollama check is opt-in: set ZW_LIVE_OLLAMA=1 (and OLLAMA_URL, OLLAMA_MODEL); see docs/guidelines/providers.md")
	}
	base := strings.TrimRight(envOr("OLLAMA_URL", "http://localhost:11434"), "/") + "/v1"
	p, err := provider.Default().New("openai-compatible")
	if err != nil {
		t.Fatalf("New(openai-compatible): %v", err)
	}
	cfg := provider.Config{Slug: "live-ollama", BaseURL: base, AuthMode: "none"}
	if err := p.Init(cfg, provider.StaticPool()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return p, envOr("OLLAMA_MODEL", "llama3.2")
}

func liveRequest(model, prompt string) *canonical.ChatRequest {
	limit := 64
	return &canonical.ChatRequest{
		Model:     model,
		Messages:  []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(prompt)}},
		MaxTokens: &limit,
	}
}

// TestLiveOllama runs the generic adapter against a real Ollama. It is not part
// of `make test` or `make conformance`: it skips unless ZW_LIVE_OLLAMA=1, and
// it uses synthetic prompts only. A SKIP is not verification.
func TestLiveOllama(t *testing.T) {
	p, model := liveAdapter(t)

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
		if len(resp.Choices) == 0 {
			t.Fatal("no choices")
		}
		if strings.TrimSpace(resp.Choices[0].Message.Content.Text()) == "" {
			t.Error("empty stream text")
		}
		if resp.Choices[0].FinishReason == "" {
			t.Error("no finish reason")
		}
		if resp.Usage == nil || resp.Usage.TotalTokens <= 0 {
			t.Errorf("usage = %+v, want total tokens > 0", resp.Usage)
		}
	})

	t.Run("tools", func(t *testing.T) {
		if os.Getenv("ZW_LIVE_OLLAMA_TOOLS") != "1" {
			t.Skip("set ZW_LIVE_OLLAMA_TOOLS=1 with a tool-capable model")
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		req := liveRequest(model, "What is the weather in Paris?")
		req.MaxTokens = nil
		req.Tools = []canonical.Tool{{Type: "function", Function: canonical.ToolFunction{
			Name:        "get_weather",
			Description: "Get the weather for a city",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}}}
		resp, err := p.Chat(ctx, req)
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if len(resp.Choices) == 0 || len(resp.Choices[0].Message.ToolCalls) == 0 {
			t.Fatalf("no tool call in reply")
		}
		args := resp.Choices[0].Message.ToolCalls[0].Function.Arguments
		if !json.Valid([]byte(args)) {
			t.Errorf("tool arguments are not valid JSON")
		}
	})

	t.Run("unknown_model", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		_, err := p.Chat(ctx, liveRequest("zapway-no-such-model", "Hello."))
		var ge *gwerr.Error
		if !errors.As(err, &ge) {
			t.Fatalf("error = %v, want *gwerr.Error", err)
		}
		if ge.Kind != gwerr.KindBadRequest || ge.Status != 404 {
			t.Errorf("kind=%q status=%d, want bad_request 404", ge.Kind, ge.Status)
		}
	})

	t.Run("list_models", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		models, err := p.ListModels(ctx)
		if err != nil {
			t.Fatalf("ListModels: %v", err)
		}
		for _, m := range models {
			if m.ID == model || strings.HasPrefix(m.ID, model+":") {
				return
			}
		}
		t.Errorf("model %q not in the %d listed models", model, len(models))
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
