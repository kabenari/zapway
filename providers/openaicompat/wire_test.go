package openaicompat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

func ptr[T any](v T) *T { return &v }

func decodeWire(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBuildRequestWire(t *testing.T) {
	def := settings{MaxTokensParam: ParamMaxTokens, StreamUsage: true}
	completion := settings{MaxTokensParam: ParamMaxCompletionTokens, StreamUsage: true}
	noUsage := settings{MaxTokensParam: ParamMaxTokens, StreamUsage: false}

	has := func(m map[string]json.RawMessage, k string) bool { _, ok := m[k]; return ok }

	tests := []struct {
		name   string
		req    func() *canonical.ChatRequest
		stream bool
		s      settings
		check  func(t *testing.T, w map[string]json.RawMessage, raw []byte)
	}{
		{"max_tokens becomes max_completion_tokens", func() *canonical.ChatRequest {
			r := userReq("x")
			r.MaxTokens = ptr(10)
			return r
		}, false, completion, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if string(w["max_completion_tokens"]) != "10" || has(w, "max_tokens") {
				t.Errorf("wire = %v", w)
			}
		}},
		{"max_completion_tokens becomes max_tokens", func() *canonical.ChatRequest {
			r := userReq("x")
			r.MaxCompletionTokens = ptr(11)
			return r
		}, false, def, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if string(w["max_tokens"]) != "11" || has(w, "max_completion_tokens") {
				t.Errorf("wire = %v", w)
			}
		}},
		{"both set, completion wins", func() *canonical.ChatRequest {
			r := userReq("x")
			r.MaxTokens, r.MaxCompletionTokens = ptr(10), ptr(20)
			return r
		}, false, def, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if string(w["max_tokens"]) != "20" || has(w, "max_completion_tokens") {
				t.Errorf("wire = %v", w)
			}
		}},
		{"reasoning effort becomes reasoning_effort and reasoning is removed", func() *canonical.ChatRequest {
			r := userReq("x")
			r.Reasoning = &canonical.ReasoningConfig{Effort: "high", BudgetTokens: ptr(500)}
			return r
		}, false, def, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if string(w["reasoning_effort"]) != `"high"` || has(w, "reasoning") {
				t.Errorf("wire = %v", w)
			}
		}},
		{"caller reasoning_effort in extra wins", func() *canonical.ChatRequest {
			r := userReq("x")
			r.Reasoning = &canonical.ReasoningConfig{Effort: "high"}
			r.Extra = canonical.Extra{"reasoning_effort": json.RawMessage(`"low"`)}
			return r
		}, false, def, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if string(w["reasoning_effort"]) != `"low"` {
				t.Errorf("reasoning_effort = %s", w["reasoning_effort"])
			}
		}},
		{"reasoning blocks stripped", func() *canonical.ChatRequest {
			r := userReq("x")
			r.Messages = append(r.Messages, canonical.Message{Role: canonical.RoleAssistant, Content: canonical.TextContent("a"),
				Reasoning: []canonical.ReasoningBlock{{Type: "thinking", Text: "t", Signature: "sig"}}})
			return r
		}, false, def, func(t *testing.T, _ map[string]json.RawMessage, raw []byte) {
			if s := string(raw); strings.Contains(s, "reasoning_blocks") || strings.Contains(s, "sig") {
				t.Errorf("body still has reasoning blocks: %s", s)
			}
		}},
		{"cache_control and citations stripped", func() *canonical.ChatRequest {
			r := userReq("x")
			r.Messages[0].Content = canonical.Content{Parts: []canonical.ContentPart{
				{Type: "text", Text: "a", CacheControl: &canonical.CacheControl{Type: "ephemeral"}},
				{Type: "text", Text: "b", Citations: []canonical.Citation{{Title: "t"}}},
			}}
			return r
		}, false, def, func(t *testing.T, _ map[string]json.RawMessage, raw []byte) {
			if s := string(raw); strings.Contains(s, "cache_control") || strings.Contains(s, "citations") || !strings.Contains(s, `"text":"a"`) {
				t.Errorf("body = %s", s)
			}
		}},
		{"extra fields, tools, tool_choice and response_format pass through", func() *canonical.ChatRequest {
			r := userReq("x")
			r.Tools = []canonical.Tool{{Type: "function", Function: canonical.ToolFunction{Name: "f"}}}
			r.ToolChoice = json.RawMessage(`"auto"`)
			r.ResponseFormat = json.RawMessage(`{"type":"json_object"}`)
			r.Extra = canonical.Extra{"service_tier": json.RawMessage(`"flex"`)}
			return r
		}, false, def, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if !has(w, "tools") || string(w["tool_choice"]) != `"auto"` || string(w["response_format"]) != `{"type":"json_object"}` || string(w["service_tier"]) != `"flex"` {
				t.Errorf("wire = %v", w)
			}
		}},
		{"stream sets include_usage", func() *canonical.ChatRequest { return userReq("x") }, true, def,
			func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
				if string(w["stream"]) != "true" || string(w["stream_options"]) != `{"include_usage":true}` {
					t.Errorf("wire = %v", w)
				}
			}},
		{"stream_usage false omits stream_options", func() *canonical.ChatRequest { return userReq("x") }, true, noUsage,
			func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
				if string(w["stream"]) != "true" || has(w, "stream_options") {
					t.Errorf("wire = %v", w)
				}
			}},
		{"non-stream clears stream and stream_options", func() *canonical.ChatRequest {
			r := userReq("x")
			r.Stream = true
			r.StreamOptions = &canonical.StreamOptions{IncludeUsage: true}
			return r
		}, false, def, func(t *testing.T, w map[string]json.RawMessage, _ []byte) {
			if has(w, "stream") || has(w, "stream_options") {
				t.Errorf("wire = %v", w)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := buildRequest(tc.req(), tc.stream, tc.s)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, decodeWire(t, raw), raw)
		})
	}
}

func TestBuildRequestDoesNotMutate(t *testing.T) {
	mk := func() *canonical.ChatRequest {
		return &canonical.ChatRequest{
			Model:     "m",
			MaxTokens: ptr(5),
			Stream:    true, StreamOptions: &canonical.StreamOptions{},
			Reasoning: &canonical.ReasoningConfig{Effort: "low"},
			Extra:     canonical.Extra{"k": json.RawMessage(`1`)},
			Messages: []canonical.Message{
				{Role: canonical.RoleUser, Content: canonical.Content{Parts: []canonical.ContentPart{
					{Type: "text", Text: "a", CacheControl: &canonical.CacheControl{Type: "ephemeral"}, Citations: []canonical.Citation{{Title: "t"}}},
				}}},
				{Role: canonical.RoleAssistant, Content: canonical.TextContent("b"), Reasoning: []canonical.ReasoningBlock{{Type: "thinking", Signature: "s"}}},
			},
		}
	}
	before, err := json.Marshal(mk())
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []bool{false, true} {
		req := mk()
		if _, err := buildRequest(req, stream, settings{MaxTokensParam: ParamMaxCompletionTokens, StreamUsage: true}); err != nil {
			t.Fatal(err)
		}
		after, _ := json.Marshal(req)
		if string(after) != string(before) {
			t.Errorf("stream=%v: request mutated\nbefore %s\nafter  %s", stream, before, after)
		}
		if !reflect.DeepEqual(req, mk()) {
			t.Errorf("stream=%v: request not deep-equal to a fresh copy", stream)
		}
	}
}
