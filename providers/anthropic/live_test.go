package anthropic

import (
	"context"
	"encoding/json"
	"errors"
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

// liveProvider builds the adapter through the default registry against the real
// API with the given key. It never logs or prints the key.
func liveProvider(t *testing.T, key string) provider.Provider {
	t.Helper()
	p, err := provider.Default().New("anthropic")
	if err != nil {
		t.Fatalf("New(anthropic): %v", err)
	}
	creds := provider.StaticPool(provider.Credential{ID: "live", Secret: secrets.NewSecret(key)})
	if err := p.Init(provider.Config{Slug: "live-anthropic", AuthMode: "api_key"}, creds); err != nil {
		t.Fatalf("Init: %v", err)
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

// TestLiveAnthropic runs the adapter against the real Anthropic API. It is not
// part of `make test` or `make conformance`: it skips unless ZW_LIVE_ANTHROPIC=1,
// reads the key from ANTHROPIC_API_KEY and the model from ANTHROPIC_MODEL, and
// uses synthetic prompts only. A SKIP is not verification.
func TestLiveAnthropic(t *testing.T) {
	if os.Getenv("ZW_LIVE_ANTHROPIC") != "1" {
		t.Skip("live Anthropic check is opt-in: set ZW_LIVE_ANTHROPIC=1 with ANTHROPIC_API_KEY and ANTHROPIC_MODEL; see docs/guidelines/providers.md")
	}
	key := os.Getenv("ANTHROPIC_API_KEY")
	model := os.Getenv("ANTHROPIC_MODEL")
	if key == "" || model == "" {
		t.Fatal("ZW_LIVE_ANTHROPIC=1 needs ANTHROPIC_API_KEY and ANTHROPIC_MODEL")
	}
	p := liveProvider(t, key)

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
		if resp.Choices[0].FinishReason != canonical.FinishToolCalls {
			t.Errorf("finish = %q, want tool_calls", resp.Choices[0].FinishReason)
		}
	})

	t.Run("bad_key", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		bad := liveProvider(t, "zapway-deliberately-invalid-key")
		_, err := bad.Chat(ctx, liveRequest(model, "Hello."))
		var ge *gwerr.Error
		if !errors.As(err, &ge) {
			t.Fatalf("error = %v, want *gwerr.Error", err)
		}
		if ge.Kind != gwerr.KindAuth || ge.Status != 401 {
			t.Errorf("kind=%q status=%d, want auth 401", ge.Kind, ge.Status)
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
