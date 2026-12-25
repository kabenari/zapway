package gemini

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

func decode(t *testing.T, body string) *canonical.ChatResponse {
	t.Helper()
	resp, err := decodeResponse([]byte(body))
	if err != nil {
		t.Fatalf("decodeResponse: %v\n%s", err, body)
	}
	return resp
}

func TestDecodeResponse(t *testing.T) {
	t.Run("envelope fields", func(t *testing.T) {
		resp := decode(t, `{"responseId":"r1","modelVersion":"gemini-test-001","candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"}]}`)
		if resp.ID != "r1" || resp.Model != "gemini-test-001" || resp.Object != "chat.completion" || resp.Created != 0 {
			t.Errorf("envelope = id %q model %q object %q created %d", resp.ID, resp.Model, resp.Object, resp.Created)
		}
		if resp.Usage != nil {
			t.Errorf("usage = %+v, want nil when usageMetadata is absent", resp.Usage)
		}
		m := resp.Choices[0].Message
		if m.Role != canonical.RoleAssistant || m.Content.Text() != "a" {
			t.Errorf("message = %+v", m)
		}
	})

	t.Run("multi-candidate", func(t *testing.T) {
		resp := decode(t, `{"candidates":[
			{"index":0,"content":{"parts":[{"text":"first"}]},"finishReason":"STOP"},
			{"index":1,"content":{"parts":[{"text":"sec"},{"text":"ond"}]},"finishReason":"MAX_TOKENS"}]}`)
		if len(resp.Choices) != 2 {
			t.Fatalf("choices = %+v", resp.Choices)
		}
		c0, c1 := resp.Choices[0], resp.Choices[1]
		if c0.Index != 0 || c0.Message.Content.Text() != "first" || c0.FinishReason != canonical.FinishStop {
			t.Errorf("choice 0 = %+v", c0)
		}
		if c1.Index != 1 || c1.Message.Content.Text() != "second" || c1.FinishReason != canonical.FinishLength {
			t.Errorf("choice 1 = %+v", c1)
		}
	})

	t.Run("missing candidate index falls back to position", func(t *testing.T) {
		resp := decode(t, `{"candidates":[{"content":{"parts":[{"text":"a"}]}},{"content":{"parts":[{"text":"b"}]}}]}`)
		if resp.Choices[0].Index != 0 || resp.Choices[1].Index != 1 {
			t.Errorf("indexes = %d, %d", resp.Choices[0].Index, resp.Choices[1].Index)
		}
	})

	t.Run("functionCall becomes tool call with call_N ids", func(t *testing.T) {
		resp := decode(t, `{"candidates":[
			{"index":0,"content":{"parts":[{"text":"calling"},
				{"functionCall":{"name":"get_weather","args":{ "city" : "Paris" }}},
				{"functionCall":{"name":"ping"}}]},"finishReason":"STOP"},
			{"index":1,"content":{"parts":[{"functionCall":{"name":"other","args":{}}}]},"finishReason":"STOP"}]}`)
		want0 := []canonical.ToolCall{
			{ID: "call_0", Type: "function", Function: canonical.ToolCallFunction{Name: "get_weather", Arguments: `{"city":"Paris"}`}},
			{ID: "call_1", Type: "function", Function: canonical.ToolCallFunction{Name: "ping", Arguments: `{}`}},
		}
		m0 := resp.Choices[0].Message
		if !reflect.DeepEqual(m0.ToolCalls, want0) {
			t.Errorf("choice 0 tool calls = %+v, want %+v", m0.ToolCalls, want0)
		}
		if m0.Content.Text() != "calling" {
			t.Errorf("text = %q", m0.Content.Text())
		}
		if got := resp.Choices[1].Message.ToolCalls; len(got) != 1 || got[0].ID != "call_0" {
			t.Errorf("ids are numbered per choice: %+v", got)
		}
	})

	t.Run("STOP with function call is tool_calls", func(t *testing.T) {
		resp := decode(t, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}]}`)
		if got := resp.Choices[0].FinishReason; got != canonical.FinishToolCalls {
			t.Errorf("finish = %q", got)
		}
	})

	t.Run("tool_calls does not hide length or content_filter", func(t *testing.T) {
		for reason, want := range map[string]canonical.FinishReason{"MAX_TOKENS": canonical.FinishLength, "SAFETY": canonical.FinishContentFilter} {
			resp := decode(t, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"`+reason+`"}]}`)
			if got := resp.Choices[0].FinishReason; got != want {
				t.Errorf("%s with a call: finish = %q, want %q", reason, got, want)
			}
		}
	})

	t.Run("each finishReason maps", func(t *testing.T) {
		tests := []struct {
			reason string
			want   canonical.FinishReason
		}{
			{"STOP", canonical.FinishStop},
			{"MAX_TOKENS", canonical.FinishLength},
			{"SAFETY", canonical.FinishContentFilter},
			{"RECITATION", canonical.FinishContentFilter},
			{"BLOCKLIST", canonical.FinishContentFilter},
			{"PROHIBITED_CONTENT", canonical.FinishContentFilter},
			{"SPII", canonical.FinishContentFilter},
			{"IMAGE_SAFETY", canonical.FinishContentFilter},
			{"LANGUAGE", canonical.FinishContentFilter},
			{"MALFORMED_FUNCTION_CALL", canonical.FinishStop},
			{"OTHER", canonical.FinishStop},
			{"FINISH_REASON_UNSPECIFIED", canonical.FinishStop},
			{"SOMETHING_NEW", canonical.FinishStop},
			{"", canonical.FinishStop},
		}
		for _, tc := range tests {
			t.Run(tc.reason, func(t *testing.T) {
				resp := decode(t, `{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"`+tc.reason+`"}]}`)
				if got := resp.Choices[0].FinishReason; got != tc.want {
					t.Errorf("finish = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("blockReason with no candidates is content_filter", func(t *testing.T) {
		resp := decode(t, `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":4,"totalTokenCount":4},"responseId":"r"}`)
		if len(resp.Choices) != 1 {
			t.Fatalf("choices = %+v", resp.Choices)
		}
		c := resp.Choices[0]
		if c.FinishReason != canonical.FinishContentFilter || c.Message.Role != canonical.RoleAssistant || c.Message.Content.Text() != "" || len(c.Message.ToolCalls) != 0 {
			t.Errorf("choice = %+v", c)
		}
		if resp.Usage == nil || resp.Usage.PromptTokens != 4 {
			t.Errorf("usage = %+v", resp.Usage)
		}
	})

	t.Run("thought parts and signatures become reasoning blocks", func(t *testing.T) {
		resp := decode(t, `{"candidates":[{"content":{"parts":[
			{"text":"step one","thought":true,"thoughtSignature":"sigT"},
			{"text":"plan only","thought":true},
			{"text":"answer","thoughtSignature":"sigA"},
			{"functionCall":{"name":"f","args":{}},"thoughtSignature":"sigF"}]},"finishReason":"STOP"}]}`)
		m := resp.Choices[0].Message
		want := []canonical.ReasoningBlock{
			{Type: "thinking", Text: "step one", Signature: "sigT"},
			{Type: "thinking", Text: "plan only"},
			{Type: "reasoning", Data: "sigA"},
			{Type: "reasoning", Data: "sigF"},
		}
		if !reflect.DeepEqual(m.Reasoning, want) {
			t.Errorf("reasoning = %+v, want %+v", m.Reasoning, want)
		}
		if m.Content.Text() != "answer" {
			t.Errorf("thought text leaked into content: %q", m.Content.Text())
		}
	})

	t.Run("candidate without content", func(t *testing.T) {
		resp := decode(t, `{"candidates":[{"finishReason":"SAFETY"}]}`)
		c := resp.Choices[0]
		if c.FinishReason != canonical.FinishContentFilter || c.Message.Content.Text() != "" {
			t.Errorf("choice = %+v", c)
		}
	})

	t.Run("signatures survive a response to request round trip", func(t *testing.T) {
		resp := decode(t, `{"candidates":[{"content":{"parts":[
			{"text":"hm","thought":true,"thoughtSignature":"sigT"},
			{"functionCall":{"name":"f","args":{"a":1}},"thoughtSignature":"sigF"}]},"finishReason":"STOP"}]}`)
		msg := resp.Choices[0].Message
		req := &canonical.ChatRequest{Model: "gemini-test", Messages: []canonical.Message{
			{Role: canonical.RoleUser, Content: canonical.TextContent("go")}, msg,
		}}
		body, err := buildRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		assertJSON(t, body, `{"contents":[{"role":"user","parts":[{"text":"go"}]},{"role":"model","parts":[
			{"text":"hm","thought":true,"thoughtSignature":"sigT"},
			{"functionCall":{"name":"f","args":{"a":1}},"thoughtSignature":"sigF"}]}]}`)
	})

	t.Run("no candidates and no blockReason is upstream", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"candidates":[]}`, `{"promptFeedback":{}}`} {
			if _, err := decodeResponse([]byte(body)); gwerr.KindOf(err) != gwerr.KindUpstream {
				t.Errorf("%s: err = %v, want KindUpstream", body, err)
			}
		}
	})

	t.Run("undecodable body is upstream", func(t *testing.T) {
		for _, body := range []string{``, `<html>`, `[1]`, `{"candidates":"x"}`, `{"candidates":[`} {
			_, err := decodeResponse([]byte(body))
			if gwerr.KindOf(err) != gwerr.KindUpstream {
				t.Errorf("%q: err = %v, want KindUpstream", body, err)
			}
			if err != nil && body != "" && strings.Contains(err.Error(), body) {
				t.Errorf("%q: error text echoes the body: %v", body, err)
			}
		}
	})
}

func TestUsageMapping(t *testing.T) {
	tests := []struct {
		name string
		meta string
		want canonical.Usage
	}{
		{"plain",
			`{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15}`,
			canonical.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
		{"thoughts tokens counted as output and as reasoning",
			`{"promptTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":7,"totalTokenCount":22}`,
			canonical.Usage{PromptTokens: 10, CompletionTokens: 12, TotalTokens: 22, ReasoningTokens: 7}},
		{"cached tokens are a subset of prompt",
			`{"promptTokenCount":100,"cachedContentTokenCount":60,"candidatesTokenCount":3,"totalTokenCount":103}`,
			canonical.Usage{PromptTokens: 100, CompletionTokens: 3, TotalTokens: 103, CachedTokens: 60}},
		{"tool use prompt tokens added to prompt",
			`{"promptTokenCount":10,"toolUsePromptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":16}`,
			canonical.Usage{PromptTokens: 14, CompletionTokens: 2, TotalTokens: 16}},
		{"total is prompt plus completion when missing",
			`{"promptTokenCount":10,"toolUsePromptTokenCount":4,"candidatesTokenCount":2,"thoughtsTokenCount":3}`,
			canonical.Usage{PromptTokens: 14, CompletionTokens: 5, TotalTokens: 19, ReasoningTokens: 3}},
		{"reported total wins over the computed one",
			`{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":9}`,
			canonical.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 9}},
		{"empty metadata", `{}`, canonical.Usage{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var u wireUsage
			if err := json.Unmarshal([]byte(tc.meta), &u); err != nil {
				t.Fatal(err)
			}
			if got := *u.canonical(); got != tc.want {
				t.Errorf("usage = %+v, want %+v", got, tc.want)
			}
			resp := decode(t, `{"candidates":[{"content":{"parts":[{"text":"x"}]}}],"usageMetadata":`+tc.meta+`}`)
			if resp.Usage == nil || *resp.Usage != tc.want {
				t.Errorf("response usage = %+v, want %+v", resp.Usage, tc.want)
			}
		})
	}
}
