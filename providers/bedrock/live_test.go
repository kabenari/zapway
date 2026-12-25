package bedrock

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
	p, err := provider.Default().New("bedrock")
	if err != nil {
		t.Fatalf("New(bedrock): %v", err)
	}
	creds := provider.StaticPool()
	if blob != "" {
		creds = provider.StaticPool(provider.Credential{ID: "live", Secret: secrets.NewSecret(blob), Weight: 1})
	}
	if err := p.Init(provider.Config{Slug: "live-bedrock", AuthMode: mode, Settings: json.RawMessage(settings)}, creds); err != nil {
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

// TestLiveBedrock runs the adapter against a real AWS account. It is not part
// of `make test` or `make conformance`: it skips unless ZW_LIVE_BEDROCK=1, takes
// the region from AWS_REGION, the model from BEDROCK_MODEL and credentials from
// the default chain (or AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY /
// AWS_SESSION_TOKEN for the access_key subtests). Prompts are synthetic and no
// body or credential is logged. A SKIP is not verification.
func TestLiveBedrock(t *testing.T) {
	if os.Getenv("ZW_LIVE_BEDROCK") != "1" {
		t.Skip("live Bedrock check is opt-in: set ZW_LIVE_BEDROCK=1 with AWS_REGION and BEDROCK_MODEL; see docs/guidelines/providers.md")
	}
	region, model := os.Getenv("AWS_REGION"), os.Getenv("BEDROCK_MODEL")
	if region == "" || model == "" {
		t.Fatal("ZW_LIVE_BEDROCK=1 needs AWS_REGION and BEDROCK_MODEL")
	}
	settings := `{"region":"` + region + `"}`
	p := liveProvider(t, "iam_role", settings, "")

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
		t.Logf("identity=%s account=%s credential_source=%s", res.Identity, res.Details["account"], res.Details["credential_source"])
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
			t.Fatal("no tool call in reply")
		}
		call := resp.Choices[0].Message.ToolCalls[0]
		if call.Function.Name != "get_weather" || !json.Valid([]byte(call.Function.Arguments)) {
			t.Errorf("tool call = %q, arguments valid=%v", call.Function.Name, json.Valid([]byte(call.Function.Arguments)))
		}
	})

	t.Run("messages_invoke", func(t *testing.T) {
		if os.Getenv("ZW_LIVE_BEDROCK_CLAUDE") != "1" {
			t.Skip("set ZW_LIVE_BEDROCK_CLAUDE=1 with a Claude BEDROCK_MODEL to run InvokeModel")
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		mn, ok := p.(provider.MessagesNative)
		if !ok {
			t.Fatal("adapter does not implement provider.MessagesNative")
		}
		body := `{"model":"ignored","max_tokens":32,"messages":[{"role":"user","content":"Reply with the single word: ready."}]}`
		res, err := mn.Messages(ctx, &provider.NativeRequest{Model: model, Body: []byte(body)})
		if err != nil {
			t.Fatalf("Messages: %v", err)
		}
		if res.Usage == nil || res.Usage.CompletionTokens <= 0 {
			t.Errorf("usage = %+v", res.Usage)
		}
	})

	t.Run("bad_credentials", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		blob := `{"access_key_id":"AKIAZAPWAYINVALID0000","secret_access_key":"zapway-deliberately-invalid-secret-key"}` //nolint:gosec // G101: a deliberately invalid fake
		bad := liveProvider(t, "access_key", settings, blob)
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

	t.Run("assume_role", func(t *testing.T) {
		arn := os.Getenv("BEDROCK_ROLE_ARN")
		if arn == "" {
			t.Skip("set BEDROCK_ROLE_ARN to run the assume_role subtest")
		}
		ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
		defer cancel()
		ar := liveProvider(t, "assume_role", `{"region":"`+region+`","role_arn":"`+arn+`"}`, "")
		res, err := ar.(provider.ConnectionTester).TestConnection(ctx)
		if err != nil {
			t.Fatalf("TestConnection: %v", err)
		}
		if !strings.Contains(res.Identity, ":assumed-role/") {
			t.Errorf("identity %q is not an assumed-role ARN", res.Identity)
		}
		t.Logf("identity=%s", res.Identity)
	})
}
