package bedrock

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

func ptr[T any](v T) *T { return &v }

func msg(role canonical.Role, text string) canonical.Message {
	return canonical.Message{Role: role, Content: canonical.TextContent(text)}
}

func norm(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("invalid JSON %q: %v", raw, err)
	}
	return v
}

func TestConverseRequestMapping(t *testing.T) {
	weather := canonical.Tool{Type: "function", Function: canonical.ToolFunction{
		Name: "get_weather", Description: "Weather", Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`), Strict: ptr(true),
	}}
	call := func(id, args string) canonical.Message {
		return canonical.Message{Role: canonical.RoleAssistant, ToolCalls: []canonical.ToolCall{
			{ID: id, Type: "function", Function: canonical.ToolCallFunction{Name: "get_weather", Arguments: args}},
		}}
	}
	toolMsg := func(id, text string) canonical.Message {
		return canonical.Message{Role: canonical.RoleTool, ToolCallID: id, Content: canonical.TextContent(text)}
	}
	image := func(url string) canonical.Message {
		return canonical.Message{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
			{Type: "text", Text: "look"}, {Type: "image_url", ImageURL: &canonical.ImageURL{URL: url}},
		}}}
	}
	user := msg(canonical.RoleUser, "hi")
	const claude = "anthropic.claude-3-5-sonnet-20241022-v2:0"

	tests := []struct {
		name    string
		req     canonical.ChatRequest
		want    string
		wantErr string // substring of the bad_request message
		code    string
	}{
		{
			name: "system and developer hoisted, multi-part text",
			req: canonical.ChatRequest{Model: claude, Messages: []canonical.Message{
				msg(canonical.RoleSystem, "S1"), user, msg(canonical.RoleDeveloper, "D1"),
				{Role: canonical.RoleAssistant, Content: canonical.Content{Parts: []canonical.ContentPart{{Type: "text", Text: "a"}, {Type: "text", Text: "b"}}}},
			}},
			want: `{"system":[{"text":"S1"},{"text":"D1"}],"messages":[{"role":"user","content":[{"text":"hi"}]},{"role":"assistant","content":[{"text":"a"},{"text":"b"}]}]}`,
		},
		{
			name: "consecutive user turns merge",
			req:  canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user, msg(canonical.RoleUser, "again")}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"},{"text":"again"}]}]}`,
		},
		{
			name: "data url image",
			req:  canonical.ChatRequest{Model: claude, Messages: []canonical.Message{image("data:image/png;base64,QUJD")}},
			want: `{"messages":[{"role":"user","content":[{"text":"look"},{"image":{"format":"png","source":{"bytes":"QUJD"}}}]}]}`,
		},
		{
			name:    "http image rejected",
			req:     canonical.ChatRequest{Model: claude, Messages: []canonical.Message{image("https://example.com/a.png")}},
			wantErr: "data URL", code: "unsupported_image_url",
		},
		{
			name: "tool call and merged tool results",
			req: canonical.ChatRequest{Model: claude, Tools: []canonical.Tool{weather}, Messages: []canonical.Message{
				user, call("c1", `{"city":"Paris"}`), toolMsg("c1", "sunny"), toolMsg("c2", "rain"),
			}},
			want: `{"messages":[
				{"role":"user","content":[{"text":"hi"}]},
				{"role":"assistant","content":[{"toolUse":{"toolUseId":"c1","name":"get_weather","input":{"city":"Paris"}}}]},
				{"role":"user","content":[{"toolResult":{"toolUseId":"c1","content":[{"text":"sunny"}]}},{"toolResult":{"toolUseId":"c2","content":[{"text":"rain"}]}}]}],
				"toolConfig":{"tools":[{"toolSpec":{"name":"get_weather","description":"Weather","inputSchema":{"json":{"type":"object","properties":{"city":{"type":"string"}}}}}}]}}`,
		},
		{
			name:    "invalid tool arguments",
			req:     canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user, call("c1", `{not json`)}},
			wantErr: "arguments",
		},
		{
			name: "reasoning blocks: signed kept, unsigned dropped, redacted kept",
			req: canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user, {
				Role: canonical.RoleAssistant, Content: canonical.TextContent("answer"),
				Reasoning: []canonical.ReasoningBlock{
					{Type: "thinking", Text: "hmm", Signature: "SIG"},
					{Type: "thinking", Text: "unsigned"},
					{Type: "redacted_thinking", Data: "REDACTED"},
				},
			}}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]},{"role":"assistant","content":[
				{"reasoningContent":{"reasoningText":{"text":"hmm","signature":"SIG"}}},{"reasoningContent":{"redactedContent":"REDACTED"}},{"text":"answer"}]}]}`,
		},
		{
			name: "cache point after a cached part",
			req: canonical.ChatRequest{Model: claude, Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
				{Type: "text", Text: "big", CacheControl: &canonical.CacheControl{Type: "ephemeral"}}, {Type: "text", Text: "q"},
			}}}}},
			want: `{"messages":[{"role":"user","content":[{"text":"big"},{"cachePoint":{"type":"default"}},{"text":"q"}]}]}`,
		},
		{
			name: "tool_choice auto",
			req:  canonical.ChatRequest{Model: claude, Tools: []canonical.Tool{weather}, ToolChoice: json.RawMessage(`"auto"`), Messages: []canonical.Message{user}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"get_weather","description":"Weather","inputSchema":{"json":{"type":"object","properties":{"city":{"type":"string"}}}}}}],"toolChoice":{"auto":{}}}}`,
		},
		{
			name: "tool_choice required",
			req:  canonical.ChatRequest{Model: claude, Tools: []canonical.Tool{weather}, ToolChoice: json.RawMessage(`"required"`), Messages: []canonical.Message{user}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"get_weather","description":"Weather","inputSchema":{"json":{"type":"object","properties":{"city":{"type":"string"}}}}}}],"toolChoice":{"any":{}}}}`,
		},
		{
			name: "tool_choice named function",
			req:  canonical.ChatRequest{Model: claude, Tools: []canonical.Tool{weather}, ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"get_weather"}}`), Messages: []canonical.Message{user}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"get_weather","description":"Weather","inputSchema":{"json":{"type":"object","properties":{"city":{"type":"string"}}}}}}],"toolChoice":{"tool":{"name":"get_weather"}}}}`,
		},
		{
			name: "tool_choice none omits toolConfig",
			req:  canonical.ChatRequest{Model: claude, Tools: []canonical.Tool{weather}, ToolChoice: json.RawMessage(`"none"`), Messages: []canonical.Message{user}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
		},
		{
			name: "inference config",
			req: canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, MaxCompletionTokens: ptr(100), MaxTokens: ptr(50),
				Temperature: ptr(0.5), TopP: ptr(0.9), Stop: canonical.StringList{"END"}, Seed: ptr(int64(7)), PresencePenalty: ptr(0.1), User: "u"},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":100,"temperature":0.5,"topP":0.9,"stopSequences":["END"]}}`,
		},
		{
			name: "reasoning effort on a Claude id",
			req:  canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, MaxTokens: ptr(32000), Reasoning: &canonical.ReasoningConfig{Effort: "medium"}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":32000},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":8192}}}`,
		},
		{
			name: "reasoning budget_tokens wins over effort",
			req:  canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, MaxTokens: ptr(32000), Reasoning: &canonical.ReasoningConfig{Effort: "low", BudgetTokens: ptr(5000)}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":32000},"additionalModelRequestFields":{"thinking":{"type":"enabled","budget_tokens":5000}}}`,
		},
		{
			name:    "reasoning on a non-Claude id",
			req:     canonical.ChatRequest{Model: "amazon.nova-pro-v1:0", Messages: []canonical.Message{user}, Reasoning: &canonical.ReasoningConfig{Effort: "high"}},
			wantErr: "only supported for Anthropic", code: "reasoning_unsupported",
		},
		{
			name:    "reasoning budget above max_tokens",
			req:     canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, MaxTokens: ptr(2000), Reasoning: &canonical.ReasoningConfig{Effort: "high"}},
			wantErr: "below max_tokens",
		},
		{
			name:    "n=2 rejected",
			req:     canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, N: ptr(2)},
			wantErr: "n must not exceed 1",
		},
		{
			name: "n=1 and response_format text accepted",
			req:  canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, N: ptr(1), ResponseFormat: json.RawMessage(`{"type":"text"}`)},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
		},
		{
			name:    "response_format json rejected",
			req:     canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, ResponseFormat: json.RawMessage(`{"type":"json_object"}`)},
			wantErr: "response_format",
		},
		{
			name: "Extra additionalModelRequestFields passes through, other Extra ignored",
			req: canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user}, Extra: canonical.Extra{
				"additionalModelRequestFields": json.RawMessage(`{"top_k":40}`), "something_else": json.RawMessage(`1`),
			}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"additionalModelRequestFields":{"top_k":40}}`,
		},
		{
			name: "empty tool result gets a placeholder",
			req:  canonical.ChatRequest{Model: claude, Messages: []canonical.Message{user, call("c1", `{}`), toolMsg("c1", "")}},
			want: `{"messages":[{"role":"user","content":[{"text":"hi"}]},{"role":"assistant","content":[{"toolUse":{"toolUseId":"c1","name":"get_weather","input":{}}}]},{"role":"user","content":[{"toolResult":{"toolUseId":"c1","content":[{"text":"(empty)"}]}}]}]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildConverse(&tc.req)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got body %s", tc.wantErr, got)
				}
				var ge *gwerr.Error
				if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest || !strings.Contains(ge.Message, tc.wantErr) {
					t.Fatalf("err = %v, want bad_request containing %q", err, tc.wantErr)
				}
				if tc.code != "" && ge.Code != tc.code {
					t.Errorf("code = %q, want %q", ge.Code, tc.code)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(norm(t, string(got)), norm(t, tc.want)) {
				t.Errorf("body mismatch\n got: %s\nwant: %s", got, tc.want)
			}
		})
	}
}

func TestConverseRequestDoesNotMutate(t *testing.T) {
	mk := func() canonical.ChatRequest {
		return canonical.ChatRequest{
			Model: "anthropic.claude-x-v1:0", MaxTokens: ptr(32000), Stop: canonical.StringList{"a"},
			Reasoning: &canonical.ReasoningConfig{Effort: "low"},
			Tools:     []canonical.Tool{{Type: "function", Function: canonical.ToolFunction{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}}},
			Extra:     canonical.Extra{"additionalModelRequestFields": json.RawMessage(`{"top_k":1}`)},
			Messages: []canonical.Message{
				msg(canonical.RoleSystem, "s"), msg(canonical.RoleUser, "u"), msg(canonical.RoleUser, "u2"),
				{Role: canonical.RoleAssistant, Reasoning: []canonical.ReasoningBlock{{Type: "thinking", Text: "t", Signature: "s"}}, ToolCalls: []canonical.ToolCall{{ID: "1", Type: "function", Function: canonical.ToolCallFunction{Name: "f", Arguments: `{"a":1}`}}}},
				{Role: canonical.RoleTool, ToolCallID: "1", Content: canonical.TextContent("r")},
			},
		}
	}
	req, orig := mk(), mk()
	if _, err := buildConverse(&req); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("buildConverse mutated the request")
	}
}

func TestConverseResponseMapping(t *testing.T) {
	t.Run("text, tool use, reasoning", func(t *testing.T) {
		raw := `{"output":{"message":{"role":"assistant","content":[
			{"reasoningContent":{"reasoningText":{"text":"think","signature":"SIG"}}},
			{"reasoningContent":{"redactedContent":"RED"}},
			{"text":"Hello "},{"text":"world"},
			{"toolUse":{"toolUseId":"t1","name":"get_weather","input":{ "city": "Paris" }}},
			{"toolUse":{"toolUseId":"t2","name":"noargs","input":null}},
			{"somethingNew":{}}]}},
			"stopReason":"tool_use","usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15}}`
		got, err := decodeConverse([]byte(raw), "req-1", "m1")
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != "req-1" || got.Object != "chat.completion" || got.Model != "m1" || got.Created != 0 {
			t.Errorf("envelope = %+v", got)
		}
		c := got.Choices[0]
		if c.FinishReason != canonical.FinishToolCalls || c.Message.Role != canonical.RoleAssistant {
			t.Errorf("choice = %+v", c)
		}
		if c.Message.Content.Text() != "Hello world" {
			t.Errorf("text = %q", c.Message.Content.Text())
		}
		wantR := []canonical.ReasoningBlock{{Type: "thinking", Text: "think", Signature: "SIG"}, {Type: "redacted_thinking", Data: "RED"}}
		if !reflect.DeepEqual(c.Message.Reasoning, wantR) {
			t.Errorf("reasoning = %+v", c.Message.Reasoning)
		}
		if len(c.Message.ToolCalls) != 2 || c.Message.ToolCalls[0].Function.Arguments != `{"city":"Paris"}` || c.Message.ToolCalls[1].Function.Arguments != `{}` {
			t.Errorf("tool calls = %+v", c.Message.ToolCalls)
		}
	})
	stops := map[string]canonical.FinishReason{
		"end_turn": canonical.FinishStop, "stop_sequence": canonical.FinishStop, "max_tokens": canonical.FinishLength,
		"tool_use": canonical.FinishToolCalls, "content_filtered": canonical.FinishContentFilter,
		"guardrail_intervened": canonical.FinishContentFilter, "brand_new_reason": canonical.FinishStop, "": canonical.FinishStop,
	}
	for in, want := range stops {
		t.Run("stop/"+in, func(t *testing.T) {
			got, err := decodeConverse([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"x"}]}},"stopReason":"`+in+`","usage":{}}`), "r", "m")
			if err != nil {
				t.Fatal(err)
			}
			if got.Choices[0].FinishReason != want {
				t.Errorf("finish = %q, want %q", got.Choices[0].FinishReason, want)
			}
		})
	}
	t.Run("usage folds cache read and write", func(t *testing.T) {
		got, err := decodeConverse([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"x"}]}},"stopReason":"end_turn","usage":{"inputTokens":10,"outputTokens":7,"totalTokens":17,"cacheReadInputTokens":100,"cacheWriteInputTokens":20}}`), "r", "m")
		if err != nil {
			t.Fatal(err)
		}
		want := canonical.Usage{PromptTokens: 130, CompletionTokens: 7, TotalTokens: 137, CachedTokens: 100, CacheCreationTokens: 20}
		if *got.Usage != want {
			t.Errorf("usage = %+v, want %+v", *got.Usage, want)
		}
	})
	t.Run("undecodable body", func(t *testing.T) {
		_, err := decodeConverse([]byte(`<html>SECRET-ECHO</html>`), "r", "m")
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindUpstream || strings.Contains(err.Error(), "SECRET-ECHO") {
			t.Errorf("err = %v", err)
		}
	})
}
