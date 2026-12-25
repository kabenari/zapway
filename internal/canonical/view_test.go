package canonical

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

func vm(role Role, parts ...string) ViewMessage { return ViewMessage{Role: role, Parts: parts} }

func mustRead(t testing.TB, name string) []byte {
	t.Helper()
	root, err := os.OpenRoot("testdata")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertView(t *testing.T, got, want ContentView) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("view mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestContentViewFromChat(t *testing.T) {
	tests := []struct {
		name string
		req  *ChatRequest
		want ContentView
	}{
		{
			name: "string content becomes one part",
			req:  &ChatRequest{Messages: []Message{{Role: RoleUser, Content: TextContent("hi")}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "hi")}},
		},
		{
			name: "text parts keep order and drop empty text",
			req: &ChatRequest{Messages: []Message{{Role: RoleUser, Content: Content{Parts: []ContentPart{
				{Type: "text", Text: "a"}, {Type: "text", Text: ""}, {Type: "text", Text: "b"},
			}}}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "a", "b")}},
		},
		{
			name: "developer role normalises to system",
			req:  &ChatRequest{Messages: []Message{{Role: RoleDeveloper, Content: TextContent("rules")}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleSystem, "rules")}},
		},
		{
			name: "tool message keeps text under role tool",
			req:  &ChatRequest{Messages: []Message{{Role: RoleTool, ToolCallID: "c1", Content: TextContent("result")}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleTool, "result")}},
		},
		{
			name: "image part is opaque not text",
			req: &ChatRequest{Messages: []Message{{Role: RoleUser, Content: Content{Parts: []ContentPart{
				{Type: "text", Text: "look"}, {Type: "image_url", ImageURL: &ImageURL{URL: "https://example.invalid/x.png"}},
			}}}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "look")}, Opaque: []string{"image_url"}},
		},
		{
			name: "tool call arguments are opaque not text",
			req: &ChatRequest{Messages: []Message{{Role: RoleAssistant, Content: TextContent("calling"), ToolCalls: []ToolCall{
				{ID: "c1", Type: "function", Function: ToolCallFunction{Name: "f", Arguments: `{"q":"x"}`}},
			}}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleAssistant, "calling")}, Opaque: []string{"tool_call"}},
		},
		{
			name: "reasoning blocks are opaque not text",
			req: &ChatRequest{Messages: []Message{{Role: RoleAssistant, Content: TextContent("answer"), Reasoning: []ReasoningBlock{
				{Type: "thinking", Text: "hidden", Signature: "sig"},
			}}}},
			want: ContentView{Messages: []ViewMessage{vm(RoleAssistant, "answer")}, Opaque: []string{"reasoning"}},
		},
		{
			name: "message with no text is dropped",
			req: &ChatRequest{Messages: []Message{
				{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Type: "function"}}},
				{Role: RoleUser, Content: TextContent("next")},
			}},
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "next")}, Opaque: []string{"tool_call"}},
		},
		{
			name: "nil request yields empty view",
			req:  nil,
			want: ContentView{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertView(t, ViewFromChat(tt.req), tt.want)
		})
	}
}

func TestContentViewFromBodyChat(t *testing.T) {
	body := []byte(`{"model":"m","unknown_top":{"a":1},"messages":[
		{"role":"developer","content":"be brief","weird":true},
		{"role":"user","content":[{"type":"text","text":"hi"},{"type":"input_audio","input_audio":{"data":"AAAA"}}]}]}`)
	got, err := ViewFromBody(SurfaceChatCompletions, body)
	if err != nil {
		t.Fatal(err)
	}
	var req ChatRequest
	if err := req.UnmarshalJSON(body); err != nil {
		t.Fatal(err)
	}
	assertView(t, got, ViewFromChat(&req))
	assertView(t, got, ContentView{
		Messages: []ViewMessage{vm(RoleSystem, "be brief"), vm(RoleUser, "hi")},
		Opaque:   []string{"input_audio"},
	})
}

func TestContentViewFromBodyMessages(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ContentView
	}{
		{
			name: "system string",
			body: `{"system":"be brief","messages":[{"role":"user","content":"hi"}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleSystem, "be brief"), vm(RoleUser, "hi")}},
		},
		{
			name: "system as text blocks",
			body: `{"system":[{"type":"text","text":"a"},{"type":"text","text":"b"}],"messages":[]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleSystem, "a", "b")}},
		},
		{
			name: "string content",
			body: `{"messages":[{"role":"user","content":"hi"}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "hi")}},
		},
		{
			name: "text blocks",
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "a", "b")}},
		},
		{
			name: "tool_result splits the message and becomes a tool message",
			body: `{"messages":[{"role":"user","content":[
				{"type":"text","text":"before"},
				{"type":"tool_result","tool_use_id":"t1","content":"result"},
				{"type":"text","text":"after"}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "before"), vm(RoleTool, "result"), vm(RoleUser, "after")}},
		},
		{
			name: "signed thinking block is opaque",
			body: `{"messages":[{"role":"assistant","content":[
				{"type":"thinking","thinking":"hidden","signature":"c2ln"},
				{"type":"redacted_thinking","data":"ZGF0YQ=="},
				{"type":"text","text":"answer"}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleAssistant, "answer")}, Opaque: []string{"thinking", "redacted_thinking"}},
		},
		{
			name: "image and document blocks are opaque",
			body: `{"messages":[{"role":"user","content":[
				{"type":"image","source":{"type":"base64","data":"AAAA"}},
				{"type":"document","source":{"type":"text","data":"x"}},
				{"type":"text","text":"summarise"}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "summarise")}, Opaque: []string{"image", "document"}},
		},
		{
			name: "unknown block type is opaque not an error",
			body: `{"messages":[{"role":"user","content":[{"type":"future_block","x":1},{"x":2},{"type":"text","text":"hi"}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "hi")}, Opaque: []string{"future_block", "unknown"}},
		},
		{
			name: "cache_control on a block does not change text",
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "hi")}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ViewFromBody(SurfaceMessages, []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			assertView(t, got, tt.want)
		})
	}

	t.Run("thinking fixture", func(t *testing.T) {
		got, err := ViewFromBody(SurfaceMessages, mustRead(t, "thinking_messages.json"))
		if err != nil {
			t.Fatal(err)
		}
		assertView(t, got, ContentView{
			Messages: []ViewMessage{vm(RoleUser, "Is 91 prime?"), vm(RoleAssistant, "No, 91 = 7 x 13."), vm(RoleUser, "Thanks.")},
			Opaque:   []string{"thinking", "redacted_thinking"},
		})
	})
}

func TestContentViewFromBodyResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
		want ContentView
	}{
		{
			name: "instructions become system",
			body: `{"instructions":"be brief","input":[]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleSystem, "be brief")}},
		},
		{
			name: "string input becomes one user message",
			body: `{"input":"hello"}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "hello")}},
		},
		{
			name: "message items with input_text and output_text",
			body: `{"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"q"},{"type":"input_image","image_url":"x"}]},
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "q"), vm(RoleAssistant, "a")}, Opaque: []string{"input_image"}},
		},
		{
			name: "function_call_output becomes a tool message",
			body: `{"input":[{"type":"function_call_output","call_id":"c1","output":"result"}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleTool, "result")}},
		},
		{
			name: "reasoning and function_call items are opaque",
			body: `{"input":[
				{"type":"reasoning","id":"rs_1","encrypted_content":"ZGF0YQ==","summary":[]},
				{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
				{"type":"web_search_call","id":"ws_1"}]}`,
			want: ContentView{Opaque: []string{"reasoning", "function_call", "web_search_call"}},
		},
		{
			name: "previous_response_id and store do not affect the view",
			body: `{"previous_response_id":"resp_x","store":true,"input":"hello"}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleUser, "hello")}},
		},
		{
			name: "easy-input message without a type field",
			body: `{"input":[{"role":"developer","content":"rules"},{"role":"user","content":"hi"}]}`,
			want: ContentView{Messages: []ViewMessage{vm(RoleSystem, "rules"), vm(RoleUser, "hi")}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ViewFromBody(SurfaceResponses, []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			assertView(t, got, tt.want)
		})
	}
}

func TestContentViewFromBodyErrors(t *testing.T) {
	tests := []struct {
		name    string
		surface Surface
		body    string
		want    error
	}{
		{"not JSON", SurfaceMessages, `{"messages":`, ErrInvalidBody},
		{"not JSON on chat", SurfaceChatCompletions, `nope`, ErrInvalidBody},
		{"JSON array at top level", SurfaceResponses, `[1,2]`, ErrInvalidBody},
		{"empty body", SurfaceMessages, ``, ErrInvalidBody},
		{"content is a number", SurfaceMessages, `{"messages":[{"role":"user","content":5}]}`, ErrUnsupportedShape},
		{"content is a number on chat", SurfaceChatCompletions, `{"messages":[{"role":"user","content":5}]}`, ErrUnsupportedShape},
		{"block is not an object", SurfaceMessages, `{"messages":[{"role":"user","content":["text"]}]}`, ErrUnsupportedShape},
		{"responses item is not an object", SurfaceResponses, `{"input":[7]}`, ErrUnsupportedShape},
		{"responses input is a number", SurfaceResponses, `{"input":7}`, ErrUnsupportedShape},
		{"messages field has wrong type", SurfaceMessages, `{"messages":"hi"}`, ErrUnsupportedShape},
		{"unknown surface", Surface("nope"), `{}`, ErrUnknownSurface},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ViewFromBody(tt.surface, []byte(tt.body))
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want errors.Is %v", err, tt.want)
			}
		})
	}

	t.Run("response side rejects an unknown surface and bad bodies", func(t *testing.T) {
		if _, err := ViewFromResponseBody(Surface("nope"), []byte(`{}`)); !errors.Is(err, ErrUnknownSurface) {
			t.Fatalf("unknown surface: err = %v", err)
		}
		for _, s := range []Surface{SurfaceChatCompletions, SurfaceMessages, SurfaceResponses} {
			if _, err := ViewFromResponseBody(s, []byte(`[1]`)); !errors.Is(err, ErrInvalidBody) {
				t.Fatalf("%s: err = %v", s, err)
			}
		}
	})
}

func TestContentViewEquivalentAcrossSurfaces(t *testing.T) {
	t.Run("plain conversation gives an identical view", func(t *testing.T) {
		want := ContentView{Messages: []ViewMessage{
			vm(RoleSystem, "You are a terse assistant."),
			vm(RoleUser, "Name a prime number."),
			vm(RoleAssistant, "Seven."),
			vm(RoleUser, "Another one, please."),
		}}
		for _, f := range []struct {
			surface Surface
			file    string
		}{
			{SurfaceChatCompletions, "convo_chat.json"},
			{SurfaceMessages, "convo_messages.json"},
			{SurfaceResponses, "convo_responses.json"},
		} {
			got, err := ViewFromBody(f.surface, mustRead(t, f.file))
			if err != nil {
				t.Fatalf("%s: %v", f.file, err)
			}
			assertView(t, got, want)
		}
	})

	t.Run("tool round trip agrees on text and differs only in opaque kind", func(t *testing.T) {
		text := []ViewMessage{
			vm(RoleUser, "Weather in Paris?"),
			vm(RoleTool, "Sunny, 21C."),
			vm(RoleAssistant, "It is sunny."),
		}
		for _, f := range []struct {
			surface Surface
			file    string
			opaque  []string
		}{
			{SurfaceChatCompletions, "tools_chat.json", []string{"tool_call"}},
			{SurfaceMessages, "tools_messages.json", []string{"tool_use"}},
			{SurfaceResponses, "tools_responses.json", []string{"function_call"}},
		} {
			got, err := ViewFromBody(f.surface, mustRead(t, f.file))
			if err != nil {
				t.Fatalf("%s: %v", f.file, err)
			}
			assertView(t, got, ContentView{Messages: text, Opaque: f.opaque})
		}
	})
}

func TestContentViewFromResponseChat(t *testing.T) {
	resp := &ChatResponse{Choices: []Choice{
		{Index: 1, Message: Message{Role: RoleAssistant, Content: TextContent("second")}},
		{Index: 0, Message: Message{Role: RoleAssistant, Content: TextContent("first"), Reasoning: []ReasoningBlock{{Type: "thinking"}}}},
		{Index: 2, Message: Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c"}}}},
	}}
	assertView(t, ViewFromChatResponse(resp), ContentView{
		Messages: []ViewMessage{vm(RoleAssistant, "first"), vm(RoleAssistant, "second")},
		Opaque:   []string{"reasoning", "tool_call"},
	})
	assertView(t, ViewFromChatResponse(nil), ContentView{})

	got, err := ViewFromResponseBody(SurfaceChatCompletions,
		[]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	assertView(t, got, ContentView{Messages: []ViewMessage{vm(RoleAssistant, "hi")}})
}

func TestContentViewFromResponseBodyMessages(t *testing.T) {
	body := `{"id":"msg_1","type":"message","role":"assistant","content":[
		{"type":"thinking","thinking":"hidden","signature":"c2ln"},
		{"type":"text","text":"answer"},
		{"type":"tool_use","id":"t1","name":"f","input":{}}]}`
	got, err := ViewFromResponseBody(SurfaceMessages, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	assertView(t, got, ContentView{
		Messages: []ViewMessage{vm(RoleAssistant, "answer")},
		Opaque:   []string{"thinking", "tool_use"},
	})
}

func TestContentViewFromResponseBodyResponses(t *testing.T) {
	body := `{"id":"resp_1","output":[
		{"type":"reasoning","id":"rs_1"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"one"}]},
		{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"two"}]}]}`
	got, err := ViewFromResponseBody(SurfaceResponses, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	assertView(t, got, ContentView{
		Messages: []ViewMessage{vm(RoleAssistant, "one"), vm(RoleAssistant, "two")},
		Opaque:   []string{"reasoning", "function_call"},
	})
}

func TestContentViewTextJoins(t *testing.T) {
	v := ContentView{Messages: []ViewMessage{vm(RoleUser, "a", "b"), vm(RoleAssistant, "c")}}
	if got := v.Messages[0].Text(); got != "a\nb" {
		t.Fatalf("ViewMessage.Text = %q", got)
	}
	if got := v.Text(); got != "a\nb\nc" {
		t.Fatalf("ContentView.Text = %q", got)
	}
	if got := (ContentView{}).Text(); got != "" {
		t.Fatalf("empty view text = %q", got)
	}
}
