package canonical

import (
	"errors"
	"testing"
)

func TestTranslationUnsafe(t *testing.T) {
	msgs := func(block string) string {
		return `{"model":"m","messages":[{"role":"assistant","content":[` + block + `]}]}`
	}
	input := func(item string) string { return `{"model":"m","input":[` + item + `]}` }
	for _, tc := range []struct {
		name    string
		surface Surface
		body    string
		want    UnsafeReason
	}{
		{"chat is canonical", SurfaceChatCompletions, `not even json`, UnsafeNone},
		{"plain messages", SurfaceMessages, `{"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f"},{"type":"custom","name":"g"}]}`, UnsafeNone},
		{"unsigned thinking", SurfaceMessages, msgs(`{"type":"thinking","thinking":"t"}`), UnsafeNone},
		{"tool use and result", SurfaceMessages, msgs(`{"type":"tool_use"},{"type":"tool_result","content":"ok"}`), UnsafeNone},
		{"signed thinking", SurfaceMessages, msgs(`{"type":"thinking","signature":"sig"}`), UnsafeSignedThinking},
		{"redacted thinking", SurfaceMessages, msgs(`{"type":"redacted_thinking","data":"x"}`), UnsafeSignedThinking},
		{"server tool", SurfaceMessages, `{"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, UnsafeServerTool},
		{"mcp servers", SurfaceMessages, `{"mcp_servers":[{"url":"https://x.test"}]}`, UnsafeServerTool},
		{"server tool history", SurfaceMessages, msgs(`{"type":"web_search_tool_result"}`), UnsafeServerTool},
		{"plain responses", SurfaceResponses, `{"input":"hi","previous_response_id":null,"tools":[{"type":"function"}]}`, UnsafeNone},
		{"function items", SurfaceResponses, input(`{"type":"function_call"},{"type":"function_call_output","output":"1"}`), UnsafeNone},
		{"previous response", SurfaceResponses, `{"previous_response_id":"resp_1"}`, UnsafePreviousResponse},
		{"conversation", SurfaceResponses, `{"conversation":{"id":"conv_1"}}`, UnsafePreviousResponse},
		{"item reference", SurfaceResponses, input(`{"type":"item_reference","id":"x"}`), UnsafePreviousResponse},
		{"encrypted reasoning", SurfaceResponses, input(`{"type":"reasoning","encrypted_content":"x"}`), UnsafeEncryptedReasoning},
		{"compaction", SurfaceResponses, input(`{"type":"compaction","encrypted_content":"x"}`), UnsafeEncryptedReasoning},
		{"server tool", SurfaceResponses, `{"tools":[{"type":"web_search"}]}`, UnsafeServerTool},
		{"server call history", SurfaceResponses, input(`{"type":"web_search_call"}`), UnsafeServerTool},
	} {
		got, err := TranslationUnsafe(tc.surface, []byte(tc.body))
		if err != nil || got != tc.want {
			t.Errorf("%s/%s: got %q, %v; want %q", tc.surface, tc.name, got, err, tc.want)
		}
	}
}

func TestTranslationUnsafeFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		surface Surface
		body    string
		want    error
	}{
		{SurfaceMessages, `[]`, ErrInvalidBody},
		{SurfaceMessages, `{"tools":{}}`, ErrUnsupportedShape},
		{SurfaceMessages, `{"messages":[1]}`, ErrUnsupportedShape},
		{SurfaceResponses, `{"tools":"x"}`, ErrUnsupportedShape},
		{SurfaceEmbeddings, `{}`, ErrUnknownSurface},
	} {
		if _, err := TranslationUnsafe(tc.surface, []byte(tc.body)); !errors.Is(err, tc.want) {
			t.Errorf("%s %s: got %v, want %v", tc.surface, tc.body, err, tc.want)
		}
	}
}
