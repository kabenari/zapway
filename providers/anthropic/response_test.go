package anthropic

import (
	"reflect"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

func msgJSON(content, stop, usage string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":` + content + `,"stop_reason":"` + stop + `","usage":` + usage + `}`
}

const plainUsage = `{"input_tokens":3,"output_tokens":2}`

func TestDecodeResponse(t *testing.T) {
	one, ten := 1, 10
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, r *canonical.ChatResponse)
	}{
		{
			name: "text",
			body: msgJSON(`[{"type":"text","text":"Hello, "},{"type":"text","text":"world","citations":[{"type":"char_location","cited_text":"src","document_title":"Doc","start_char_index":1,"end_char_index":10},{"type":"web_search_result_location","url":"https://example.com/a","document_title":"A","cited_text":"x"}]}]`, "end_turn", plainUsage),
			check: func(t *testing.T, r *canonical.ChatResponse) {
				if r.ID != "msg_1" || r.Model != "claude-test" || r.Object != "chat.completion" || r.Created != 0 {
					t.Errorf("envelope = id %q model %q object %q created %d", r.ID, r.Model, r.Object, r.Created)
				}
				if len(r.Choices) != 1 || r.Choices[0].Index != 0 || r.Choices[0].FinishReason != canonical.FinishStop {
					t.Fatalf("choices = %+v", r.Choices)
				}
				m := r.Choices[0].Message
				if m.Role != canonical.RoleAssistant || m.Content.Text() != "Hello, world" || len(m.Content.Parts) != 1 {
					t.Errorf("message = %+v", m)
				}
				want := []canonical.Citation{
					{Type: "char_location", Title: "Doc", Text: "src", Start: &one, End: &ten},
					{Type: "web_search_result_location", Title: "A", URL: "https://example.com/a", Text: "x"},
				}
				if got := m.Content.Parts[0].Citations; !reflect.DeepEqual(got, want) {
					t.Errorf("citations = %+v, want %+v", got, want)
				}
			},
		},
		{
			name: "thinking and redacted_thinking",
			body: msgJSON(`[{"type":"thinking","thinking":"hmm","signature":"sig=="},{"type":"redacted_thinking","data":"ENC"},{"type":"text","text":"answer"}]`, "end_turn", plainUsage),
			check: func(t *testing.T, r *canonical.ChatResponse) {
				m := r.Choices[0].Message
				want := []canonical.ReasoningBlock{
					{Type: "thinking", Text: "hmm", Signature: "sig=="},
					{Type: "redacted_thinking", Data: "ENC"},
				}
				if !reflect.DeepEqual(m.Reasoning, want) || m.Content.Text() != "answer" {
					t.Errorf("reasoning = %+v content = %q", m.Reasoning, m.Content.Text())
				}
			},
		},
		{
			name: "tool_use",
			body: msgJSON(`[{"type":"text","text":"calling"},{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{ "city" : "Paris", "n": [1, 2] }},{"type":"tool_use","id":"toolu_2","name":"noargs"}]`, "tool_use", plainUsage),
			check: func(t *testing.T, r *canonical.ChatResponse) {
				c := r.Choices[0]
				want := []canonical.ToolCall{
					{ID: "toolu_1", Type: "function", Function: canonical.ToolCallFunction{Name: "get_weather", Arguments: `{"city":"Paris","n":[1,2]}`}},
					{ID: "toolu_2", Type: "function", Function: canonical.ToolCallFunction{Name: "noargs", Arguments: `{}`}},
				}
				if !reflect.DeepEqual(c.Message.ToolCalls, want) || c.FinishReason != canonical.FinishToolCalls || c.Message.Content.Text() != "calling" {
					t.Errorf("tool calls = %+v finish = %q", c.Message.ToolCalls, c.FinishReason)
				}
			},
		},
		{
			name: "tool only has no content parts",
			body: msgJSON(`[{"type":"tool_use","id":"t","name":"f","input":{}}]`, "tool_use", plainUsage),
			check: func(t *testing.T, r *canonical.ChatResponse) {
				if len(r.Choices[0].Message.Content.Parts) != 0 {
					t.Errorf("content = %+v, want none", r.Choices[0].Message.Content)
				}
			},
		},
		{
			name: "unknown block ignored",
			body: msgJSON(`[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"q":"x"}},{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[]},{"type":"text","text":"found it"}]`, "end_turn", plainUsage),
			check: func(t *testing.T, r *canonical.ChatResponse) {
				m := r.Choices[0].Message
				if m.Content.Text() != "found it" || len(m.ToolCalls) != 0 || len(m.Reasoning) != 0 {
					t.Errorf("message = %+v", m)
				}
			},
		},
		{
			name: "usage is attached",
			body: msgJSON(`[{"type":"text","text":"x"}]`, "end_turn", `{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":4,"cache_creation_input_tokens":2}`),
			check: func(t *testing.T, r *canonical.ChatResponse) {
				want := canonical.Usage{PromptTokens: 16, CompletionTokens: 5, TotalTokens: 21, CachedTokens: 4, CacheCreationTokens: 2}
				if r.Usage == nil || *r.Usage != want {
					t.Errorf("usage = %+v, want %+v", r.Usage, want)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := decodeResponse([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, r)
		})
	}

	t.Run("each stop_reason maps", func(t *testing.T) {
		stops := []struct {
			stop string
			want canonical.FinishReason
		}{
			{"end_turn", canonical.FinishStop},
			{"stop_sequence", canonical.FinishStop},
			{"max_tokens", canonical.FinishLength},
			{"model_context_window_exceeded", canonical.FinishLength},
			{"tool_use", canonical.FinishToolCalls},
			{"refusal", canonical.FinishContentFilter},
			{"pause_turn", canonical.FinishStop},
			{"something_new", canonical.FinishStop},
			{"", canonical.FinishStop},
		}
		for _, s := range stops {
			t.Run(s.stop, func(t *testing.T) {
				r, err := decodeResponse([]byte(msgJSON(`[]`, s.stop, plainUsage)))
				if err != nil {
					t.Fatal(err)
				}
				if got := r.Choices[0].FinishReason; got != s.want {
					t.Errorf("finish = %q, want %q", got, s.want)
				}
				if got := finishReason(s.stop); got != s.want {
					t.Errorf("finishReason(%q) = %q, want %q", s.stop, got, s.want)
				}
			})
		}
	})

	t.Run("undecodable body is upstream", func(t *testing.T) {
		for name, body := range map[string]string{
			"not json":       "<html>",
			"wrong shape":    `[1,2]`,
			"empty object":   `{}`,
			"error envelope": `{"type":"error","error":{"type":"api_error","message":"m"}}`,
			"empty":          ``,
		} {
			t.Run(name, func(t *testing.T) {
				r, err := decodeResponse([]byte(body))
				if r != nil || gwerr.KindOf(err) != gwerr.KindUpstream {
					t.Fatalf("resp=%v err=%v, want nil and KindUpstream", r, err)
				}
			})
		}
	})
}

func TestUsageMapping(t *testing.T) {
	tests := []struct {
		name string
		in   wireUsage
		want canonical.Usage
	}{
		{"plain", wireUsage{InputTokens: 10, OutputTokens: 5}, canonical.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
		{"cache read and creation folded into prompt",
			wireUsage{InputTokens: 10, OutputTokens: 5, CacheReadInputTokens: 100, CacheCreationInputTokens: 20},
			canonical.Usage{PromptTokens: 130, CompletionTokens: 5, TotalTokens: 135, CachedTokens: 100, CacheCreationTokens: 20}},
		{"cache read only",
			wireUsage{InputTokens: 1, OutputTokens: 2, CacheReadInputTokens: 50},
			canonical.Usage{PromptTokens: 51, CompletionTokens: 2, TotalTokens: 53, CachedTokens: 50}},
		{"all cached", wireUsage{CacheReadInputTokens: 9, OutputTokens: 1}, canonical.Usage{PromptTokens: 9, CompletionTokens: 1, TotalTokens: 10, CachedTokens: 9}},
		{"zero", wireUsage{}, canonical.Usage{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := *tc.in.canonical()
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if got.CachedTokens > got.PromptTokens {
				t.Errorf("cached tokens (%d) exceed prompt tokens (%d)", got.CachedTokens, got.PromptTokens)
			}
			if got.CachedTokens+got.CacheCreationTokens > got.PromptTokens {
				t.Errorf("cache read+creation (%d) exceed prompt tokens (%d)", got.CachedTokens+got.CacheCreationTokens, got.PromptTokens)
			}
			if got.TotalTokens != got.PromptTokens+got.CompletionTokens {
				t.Errorf("total %d != prompt %d + completion %d", got.TotalTokens, got.PromptTokens, got.CompletionTokens)
			}
			if got.ReasoningTokens != 0 {
				t.Errorf("reasoning tokens = %d, want 0", got.ReasoningTokens)
			}
		})
	}

	t.Run("merge keeps the larger counter", func(t *testing.T) {
		a := wireUsage{InputTokens: 10, OutputTokens: 1, CacheReadInputTokens: 6}
		b := wireUsage{InputTokens: 3, OutputTokens: 9, CacheCreationInputTokens: 2}
		want := wireUsage{InputTokens: 10, OutputTokens: 9, CacheReadInputTokens: 6, CacheCreationInputTokens: 2}
		if got := a.merge(b); got != want {
			t.Errorf("merge = %+v, want %+v", got, want)
		}
		if got := b.merge(a); got != want {
			t.Errorf("merge is not symmetric: %+v", got)
		}
	})
}
