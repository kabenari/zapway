package vertex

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

// liveProvider builds the adapter through the default registry. It never logs
// or prints a credential.
func liveProvider(t *testing.T, mode, settings, blob string) provider.Provider {
	t.Helper()
	p, err := provider.Default().New("vertex")
	if err != nil {
		t.Fatalf("New(vertex): %v", err)
	}
	creds := provider.StaticPool()
	if blob != "" {
		creds = provider.StaticPool(provider.Credential{ID: "live", Secret: secrets.NewSecret(blob), Weight: 1})
	}
	if err := p.Init(provider.Config{Slug: "live-vertex", AuthMode: mode, Settings: json.RawMessage(settings)}, creds); err != nil {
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

// TestLiveVertex runs the adapter against a real Google Cloud project. It is
// not part of `make test` or `make conformance`: it skips unless
// ZW_LIVE_VERTEX=1. It takes VERTEX_PROJECT, VERTEX_REGION and VERTEX_MODEL (a
// Gemini id) from the environment, and credentials from Application Default
// Credentials (GOOGLE_APPLICATION_CREDENTIALS or gcloud). Optional:
// VERTEX_CLAUDE_MODEL (Claude subtests), VERTEX_SA_KEY_FILE (key-mode subtests)
// and VERTEX_IMPERSONATE_SA (impersonation subtest). Prompts are synthetic and
// no body, token or key is logged. A SKIP is not verification.
func TestLiveVertex(t *testing.T) {
	if os.Getenv("ZW_LIVE_VERTEX") != "1" {
		t.Skip("live Vertex check is opt-in: set ZW_LIVE_VERTEX=1 with VERTEX_PROJECT, VERTEX_REGION and VERTEX_MODEL; see docs/guidelines/providers.md")
	}
	project, region, model := os.Getenv("VERTEX_PROJECT"), os.Getenv("VERTEX_REGION"), os.Getenv("VERTEX_MODEL")
	if project == "" || region == "" || model == "" {
		t.Fatal("ZW_LIVE_VERTEX=1 needs VERTEX_PROJECT, VERTEX_REGION and VERTEX_MODEL")
	}
	settings := `{"project_id":"` + project + `","region":"` + region + `"}`
	p := liveProvider(t, modeADC, settings, "")

	t.Run("test_connection", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		ct, ok := p.(provider.ConnectionTester)
		if !ok {
			t.Fatal("adapter does not implement provider.ConnectionTester")
		}
		res, err := ct.TestConnection(ctx)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		if res.Identity == "" {
			t.Fatal("empty identity")
		}
		t.Logf("identity=%s credential_source=%s", res.Identity, res.Details["credential_source"])
	})

	t.Run("chat", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		resp, err := p.Chat(ctx, liveRequest(model, "Reply with the single word: ready."))
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if len(resp.Choices) == 0 || strings.TrimSpace(resp.Choices[0].Message.Content.Text()) == "" {
			t.Error("empty chat text")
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
		if resp.Usage == nil || resp.Usage.PromptTokens <= 0 {
			t.Errorf("usage = %+v, want prompt tokens > 0", resp.Usage)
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
			t.Fatal("no tool call in reply")
		}
		call := resp.Choices[0].Message.ToolCalls[0]
		if call.Function.Name != "get_weather" || !json.Valid([]byte(call.Function.Arguments)) {
			t.Errorf("tool call = %q, arguments valid=%v", call.Function.Name, json.Valid([]byte(call.Function.Arguments)))
		}
	})

	claude := os.Getenv("VERTEX_CLAUDE_MODEL")
	t.Run("claude_chat", func(t *testing.T) {
		if claude == "" {
			t.Skip("set VERTEX_CLAUDE_MODEL to run the Claude rawPredict subtests")
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		resp, err := p.Chat(ctx, liveRequest(claude, "Reply with the single word: ready."))
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if len(resp.Choices) == 0 || strings.TrimSpace(resp.Choices[0].Message.Content.Text()) == "" {
			t.Error("empty chat text")
		}
	})

	t.Run("claude_messages_native", func(t *testing.T) {
		if claude == "" {
			t.Skip("set VERTEX_CLAUDE_MODEL to run the Claude rawPredict subtests")
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		mn, ok := p.(provider.MessagesNative)
		if !ok {
			t.Fatal("adapter does not implement provider.MessagesNative")
		}
		body := `{"model":"ignored","max_tokens":32,"messages":[{"role":"user","content":"Reply with the single word: ready."}]}`
		res, err := mn.Messages(ctx, &provider.NativeRequest{Model: claude, Body: []byte(body)})
		if err != nil {
			t.Fatalf("Messages: %v", err)
		}
		if res.Usage == nil || res.Usage.CompletionTokens <= 0 {
			t.Errorf("usage = %+v", res.Usage)
		}
	})

	t.Run("key_mode", func(t *testing.T) {
		file := os.Getenv("VERTEX_SA_KEY_FILE")
		if file == "" {
			t.Skip("set VERTEX_SA_KEY_FILE to a service-account key file to run the key-mode subtest")
		}
		blob, err := os.ReadFile(file) //nolint:gosec // G304: a path the operator named for this opt-in check
		if err != nil {
			t.Fatalf("read key file: %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		kp := liveProvider(t, modeKey, settings, string(blob))
		res, err := kp.(provider.ConnectionTester).TestConnection(ctx)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		t.Logf("identity=%s", res.Identity)
	})

	t.Run("impersonation", func(t *testing.T) {
		target := os.Getenv("VERTEX_IMPERSONATE_SA")
		if target == "" {
			t.Skip("set VERTEX_IMPERSONATE_SA to run the impersonation subtest")
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		ip := liveProvider(t, modeImpersonation, `{"project_id":"`+project+`","region":"`+region+`","target_service_account":"`+target+`"}`, "")
		res, err := ip.(provider.ConnectionTester).TestConnection(ctx)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		if res.Identity != target {
			t.Errorf("identity = %q, want the target service account", res.Identity)
		}
	})

	t.Run("bad_credentials", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		bad := liveProvider(t, modeKey, settings, `{"type":"service_account","client_email":"zapway-invalid@example.iam.gserviceaccount.com","private_key":"not a key"}`)
		_, err := bad.Chat(ctx, liveRequest(model, "Hello."))
		var ge *gwerr.Error
		if !errors.As(err, &ge) {
			t.Fatalf("error = %v, want *gwerr.Error", err)
		}
		if ge.Kind != gwerr.KindAuth {
			t.Errorf("kind=%q, want auth", ge.Kind)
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
		for {
			if _, err := s.Next(ctx); err != nil {
				return // cancelled or finished: either ends the stream cleanly
			}
		}
	})
}
