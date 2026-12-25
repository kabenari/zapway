package anthropic

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

func msg(role canonical.Role, text string) canonical.Message {
	return canonical.Message{Role: role, Content: canonical.TextContent(text)}
}

func ptr[T any](v T) *T { return &v }

func defaultSettings() settings { return settings{Version: defaultVersion, DefaultMaxTokens: 4096} }

// normalise round-trips JSON through any so formatting and key order do not matter.
func normalise(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("invalid JSON %q: %v", raw, err)
	}
	return v
}

func TestBuildRequest(t *testing.T) {
	weatherTool := canonical.Tool{Type: "function", Function: canonical.ToolFunction{
		Name: "get_weather", Description: "Weather", Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`), Strict: ptr(true),
	}}
	assistantCall := func(id, args string) canonical.Message {
		return canonical.Message{Role: canonical.RoleAssistant, ToolCalls: []canonical.ToolCall{
			{ID: id, Type: "function", Function: canonical.ToolCallFunction{Name: "f", Arguments: args}},
		}}
	}
	imageMsg := func(url string) canonical.Message {
		return canonical.Message{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
			{Type: "text", Text: "look"}, {Type: "image_url", ImageURL: &canonical.ImageURL{URL: url}},
		}}}
	}
	user := msg(canonical.RoleUser, "hi")
	const pre = `{"model":"claude-test","max_tokens":4096,`

	tests := []struct {
		name    string
		req     canonical.ChatRequest
		s       settings
		stream  bool
		want    string // full JSON body, when the request is valid
		wantErr string // substring of the bad_request message, when it is not
	}{
		{
			name: "system and developer messages hoisted",
			req: canonical.ChatRequest{Messages: []canonical.Message{
				msg(canonical.RoleSystem, "S1"), user, msg(canonical.RoleDeveloper, "D1"), msg(canonical.RoleAssistant, "ok"),
				msg(canonical.RoleSystem, "S2"), msg(canonical.RoleUser, "more"),
			}},
			want: pre + `"system":[{"type":"text","text":"S1"},{"type":"text","text":"D1"},{"type":"text","text":"S2"}],"messages":[
				{"role":"user","content":[{"type":"text","text":"hi"}]},
				{"role":"assistant","content":[{"type":"text","text":"ok"}]},
				{"role":"user","content":[{"type":"text","text":"more"}]}]}`,
		},
		{
			name: "consecutive same-role messages merge",
			req: canonical.ChatRequest{Messages: []canonical.Message{
				msg(canonical.RoleUser, "a"), msg(canonical.RoleUser, "b"), msg(canonical.RoleAssistant, "c"), msg(canonical.RoleAssistant, "d"),
			}},
			want: pre + `"messages":[
				{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},
				{"role":"assistant","content":[{"type":"text","text":"c"},{"type":"text","text":"d"}]}]}`,
		},
		{
			name: "tool messages become one user turn with tool_result first",
			req: canonical.ChatRequest{Messages: []canonical.Message{
				user,
				{Role: canonical.RoleAssistant, ToolCalls: []canonical.ToolCall{
					{ID: "t1", Type: "function", Function: canonical.ToolCallFunction{Name: "f", Arguments: `{"a": 1}`}},
					{ID: "t2", Type: "function", Function: canonical.ToolCallFunction{Name: "g", Arguments: `{}`}},
				}},
				{Role: canonical.RoleTool, ToolCallID: "t1", Content: canonical.TextContent("r1")},
				{Role: canonical.RoleTool, ToolCallID: "t2", Content: canonical.TextContent("r2")},
				msg(canonical.RoleUser, "thanks"),
			}},
			want: pre + `"messages":[
				{"role":"user","content":[{"type":"text","text":"hi"}]},
				{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{"a":1}},{"type":"tool_use","id":"t2","name":"g","input":{}}]},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"r1"}]},
					{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"r2"}]},
					{"type":"text","text":"thanks"}]}]}`,
		},
		{
			name: "tool_result moves ahead of text already in the user turn",
			req: canonical.ChatRequest{Messages: []canonical.Message{
				user, assistantCall("t1", `{}`), msg(canonical.RoleUser, "note"),
				{Role: canonical.RoleTool, ToolCallID: "t1", Content: canonical.TextContent("r1")},
			}},
			want: pre + `"messages":[
				{"role":"user","content":[{"type":"text","text":"hi"}]},
				{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"r1"}]},{"type":"text","text":"note"}]}]}`,
		},
		{
			name: "assistant reasoning blocks precede text and tool_use",
			req: canonical.ChatRequest{Messages: []canonical.Message{user, {
				Role:    canonical.RoleAssistant,
				Content: canonical.TextContent("answer"),
				Reasoning: []canonical.ReasoningBlock{
					{Type: "thinking", Text: "hmm", Signature: "sig=="},
					{Type: "thinking", Text: "unsigned from another provider"},
					{Type: "redacted_thinking", Data: "ENC"},
				},
				ToolCalls: []canonical.ToolCall{{ID: "t1", Type: "function", Function: canonical.ToolCallFunction{Name: "f", Arguments: `{}`}}},
			}}},
			want: pre + `"messages":[
				{"role":"user","content":[{"type":"text","text":"hi"}]},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"hmm","signature":"sig=="},
					{"type":"redacted_thinking","data":"ENC"},
					{"type":"text","text":"answer"},
					{"type":"tool_use","id":"t1","name":"f","input":{}}]}]}`,
		},
		{
			name: "tool call arguments parsed to input",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user, assistantCall("t1", ` { "city" : "Paris" } `)}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{"city":"Paris"}}]}]}`,
		},
		{
			name: "empty arguments become {}",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user, assistantCall("t1", "")}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]}]}`,
		},
		{name: "invalid arguments are bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user, assistantCall("t1", `{not json`)}}, wantErr: "arguments"},
		{name: "non-object arguments are bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user, assistantCall("t1", `[1]`)}}, wantErr: "arguments"},
		{
			name: "data URL image becomes base64 source",
			req:  canonical.ChatRequest{Messages: []canonical.Message{imageMsg("data:image/png;base64,QUJD")}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"QUJD"}}]}]}`,
		},
		{
			name: "https image becomes url source",
			req:  canonical.ChatRequest{Messages: []canonical.Message{imageMsg("https://example.com/a.png")}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`,
		},
		{name: "malformed data URL is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{imageMsg("data:image/png,QUJD")}}, wantErr: "data URL"},
		{name: "image URL with another scheme is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{imageMsg("ftp://example.com/a.png")}}, wantErr: "image URL"},
		{
			name: "unknown part type is bad_request",
			req: canonical.ChatRequest{Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
				{Type: "input_audio"},
			}}}}},
			wantErr: "input_audio",
		},
		{
			name: "image in a system message is bad_request",
			req: canonical.ChatRequest{Messages: []canonical.Message{{Role: canonical.RoleSystem, Content: canonical.Content{Parts: []canonical.ContentPart{
				{Type: "image_url", ImageURL: &canonical.ImageURL{URL: "https://example.com/a.png"}},
			}}}, user}},
			wantErr: "image",
		},
		{
			name: "cache_control forwarded",
			req: canonical.ChatRequest{Messages: []canonical.Message{
				{Role: canonical.RoleSystem, Content: canonical.Content{Parts: []canonical.ContentPart{
					{Type: "text", Text: "S", CacheControl: &canonical.CacheControl{Type: "ephemeral", TTL: "1h"}},
				}}},
				{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
					{Type: "text", Text: "U", CacheControl: &canonical.CacheControl{Type: "ephemeral"}},
				}}},
			}},
			want: pre + `"system":[{"type":"text","text":"S","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[{"type":"text","text":"U","cache_control":{"type":"ephemeral"}}]}]}`,
		},
		{
			name: "tools mapped and strict dropped",
			req: canonical.ChatRequest{Messages: []canonical.Message{user}, Tools: []canonical.Tool{
				weatherTool, {Type: "function", Function: canonical.ToolFunction{Name: "noparams"}},
			}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tools":[
				{"name":"get_weather","description":"Weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}},
				{"name":"noparams","input_schema":{"type":"object"}}]}`,
		},
		{name: "non-function tool is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, Tools: []canonical.Tool{{Type: "retrieval"}}}, wantErr: "tool type"},
		{
			name: "tool_choice auto",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, ToolChoice: json.RawMessage(`"auto"`)},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tool_choice":{"type":"auto"}}`,
		},
		{
			name: "tool_choice none",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, ToolChoice: json.RawMessage(`"none"`)},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tool_choice":{"type":"none"}}`,
		},
		{
			name: "tool_choice required",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, ToolChoice: json.RawMessage(`"required"`)},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tool_choice":{"type":"any"}}`,
		},
		{
			name: "tool_choice named function",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"get_weather"}}`)},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"tool_choice":{"type":"tool","name":"get_weather"}}`,
		},
		{name: "tool_choice unknown string is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, ToolChoice: json.RawMessage(`"sometimes"`)}, wantErr: "tool_choice"},
		{name: "tool_choice unknown shape is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, ToolChoice: json.RawMessage(`{"type":"function"}`)}, wantErr: "tool_choice"},
		{
			name: "max_tokens defaults from settings",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}},
			s:    settings{Version: defaultVersion, DefaultMaxTokens: 1000},
			want: `{"model":"claude-test","max_tokens":1000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		},
		{
			name: "output limit wins",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, MaxTokens: ptr(50)},
			want: `{"model":"claude-test","max_tokens":50,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		},
		{name: "max_tokens below 1 is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, MaxTokens: ptr(0)}, wantErr: "max_tokens"},
		{name: "n greater than 1 is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, N: ptr(2)}, wantErr: "n must not exceed 1"},
		{
			name: "n of 1 is fine and unsupported sampling fields are dropped",
			req: canonical.ChatRequest{Messages: []canonical.Message{user}, N: ptr(1), Seed: ptr(int64(7)),
				PresencePenalty: ptr(0.5), FrequencyPenalty: ptr(0.5)},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		},
		{
			name: "sampling, stop, user and stream",
			req: canonical.ChatRequest{Messages: []canonical.Message{user}, Temperature: ptr(2.5), TopP: ptr(0.9),
				Stop: canonical.StringList{"END", "STOP"}, User: "u-1"},
			stream: true,
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"stream":true,"temperature":2.5,"top_p":0.9,
				"stop_sequences":["END","STOP"],"metadata":{"user_id":"u-1"}}`,
		},
		{
			name: "top_k read from extra",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, Extra: canonical.Extra{"top_k": json.RawMessage(`40`)}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"top_k":40}`,
		},
		{name: "top_k of the wrong type is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, Extra: canonical.Extra{"top_k": json.RawMessage(`"x"`)}}, wantErr: "top_k"},
		{
			name: "reasoning effort maps to budget",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, MaxTokens: ptr(32000), Reasoning: &canonical.ReasoningConfig{Effort: "high"}},
			want: `{"model":"claude-test","max_tokens":32000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":16384}}`,
		},
		{
			name: "reasoning low and medium budgets",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, MaxTokens: ptr(8000), Reasoning: &canonical.ReasoningConfig{Effort: "medium"}},
			want: `{"model":"claude-test","max_tokens":8000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":4096}}`,
		},
		{
			name: "explicit budget wins over effort",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, Reasoning: &canonical.ReasoningConfig{Effort: "high", BudgetTokens: ptr(2048)}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":{"type":"enabled","budget_tokens":2048}}`,
		},
		{
			name: "empty reasoning config sends no thinking",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, Reasoning: &canonical.ReasoningConfig{}},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		},
		{name: "budget not below max_tokens is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, MaxTokens: ptr(2000), Reasoning: &canonical.ReasoningConfig{BudgetTokens: ptr(2000)}}, wantErr: "below max_tokens"},
		{name: "effort budget not below default max_tokens is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, Reasoning: &canonical.ReasoningConfig{Effort: "medium"}}, wantErr: "below max_tokens"},
		{name: "budget under the minimum is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, Reasoning: &canonical.ReasoningConfig{BudgetTokens: ptr(100)}}, wantErr: "at least"},
		{name: "unknown effort is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, Reasoning: &canonical.ReasoningConfig{Effort: "extreme"}}, wantErr: "effort"},
		{name: "response_format json_object is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, ResponseFormat: json.RawMessage(`{"type":"json_object"}`)}, wantErr: "response_format"},
		{name: "response_format json_schema is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user}, ResponseFormat: json.RawMessage(`{"type":"json_schema","json_schema":{"name":"x"}}`)}, wantErr: "response_format"},
		{
			name: "response_format text is accepted",
			req:  canonical.ChatRequest{Messages: []canonical.Message{user}, ResponseFormat: json.RawMessage(`{"type":"text"}`)},
			want: pre + `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
		},
		{name: "unsupported role is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user, {Role: "function", Content: canonical.TextContent("x")}}}, wantErr: "role"},
		{name: "tool message without tool_call_id is bad_request", req: canonical.ChatRequest{Messages: []canonical.Message{user, {Role: canonical.RoleTool, Content: canonical.TextContent("x")}}}, wantErr: "tool_call_id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.Model = "claude-test"
			s := tc.s
			if s == (settings{}) {
				s = defaultSettings()
			}
			got, err := buildRequest(&req, tc.stream, s)
			if tc.wantErr != "" {
				var ge *gwerr.Error
				if got != nil || !asGwerr(err, &ge) || ge.Kind != gwerr.KindBadRequest || !strings.Contains(ge.Message, tc.wantErr) {
					t.Fatalf("got %s err=%#v, want bad_request containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildRequest: %v", err)
			}
			if g, w := normalise(t, string(got)), normalise(t, tc.want); !reflect.DeepEqual(g, w) {
				t.Errorf("body mismatch:\n got  %s\n want %s", got, tc.want)
			}
		})
	}
}

func asGwerr(err error, target **gwerr.Error) bool { return errors.As(err, target) }

// richRequest builds a request touching every field the builder reads.
func richRequest() *canonical.ChatRequest {
	return &canonical.ChatRequest{
		Model: "claude-test",
		Messages: []canonical.Message{
			{Role: canonical.RoleSystem, Content: canonical.Content{Parts: []canonical.ContentPart{
				{Type: "text", Text: "S", CacheControl: &canonical.CacheControl{Type: "ephemeral", TTL: "1h"}},
			}}},
			msg(canonical.RoleUser, "a"),
			msg(canonical.RoleUser, "b"),
			{
				Role:      canonical.RoleAssistant,
				Content:   canonical.TextContent("thinking done"),
				Reasoning: []canonical.ReasoningBlock{{Type: "thinking", Text: "t", Signature: "s"}, {Type: "redacted_thinking", Data: "d"}},
				ToolCalls: []canonical.ToolCall{{ID: "t1", Type: "function", Function: canonical.ToolCallFunction{Name: "f", Arguments: ` { "x" : 1 } `}}},
			},
			{Role: canonical.RoleTool, ToolCallID: "t1", Content: canonical.TextContent("r")},
			{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
				{Type: "image_url", ImageURL: &canonical.ImageURL{URL: "data:image/png;base64,QUJD"}},
			}}},
		},
		MaxTokens:   ptr(9000),
		Temperature: ptr(0.3),
		TopP:        ptr(0.8),
		N:           ptr(1),
		Stop:        canonical.StringList{"x", "y"},
		Tools: []canonical.Tool{{Type: "function", Function: canonical.ToolFunction{
			Name: "f", Parameters: json.RawMessage(`{ "type" : "object" }`), Strict: ptr(true),
		}}},
		ToolChoice: json.RawMessage(` {"type":"function","function":{"name":"f"}} `),
		Reasoning:  &canonical.ReasoningConfig{Effort: "low"},
		User:       "u",
		Extra:      canonical.Extra{"top_k": json.RawMessage(`5`), "unknown": json.RawMessage(`{"a":1}`)},
	}
}

func TestBuildRequestDoesNotMutate(t *testing.T) {
	for _, stream := range []bool{false, true} {
		req := richRequest()
		before, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // the router reuses the request across fallback attempts
			if _, err := buildRequest(req, stream, defaultSettings()); err != nil {
				t.Fatalf("buildRequest: %v", err)
			}
		}
		after, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Errorf("stream=%v: request changed:\n before %s\n after  %s", stream, before, after)
		}
		if !reflect.DeepEqual(req, richRequest()) {
			t.Errorf("stream=%v: request is no longer deep-equal to a fresh copy", stream)
		}
	}
}
