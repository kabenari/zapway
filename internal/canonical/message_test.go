package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestMessageContentJSON(t *testing.T) {
	decode := []struct {
		name  string
		in    string
		parts int
		text  string
	}{
		{"string form decodes to one text part", `{"role":"user","content":"hi"}`, 1, "hi"},
		{"array form decodes to parts", `{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`, 2, "a\nb"},
		{"null form decodes to no parts", `{"role":"assistant","content":null}`, 0, ""},
		{"missing content decodes to no parts", `{"role":"assistant"}`, 0, ""},
	}
	for _, tt := range decode {
		t.Run(tt.name, func(t *testing.T) {
			var m Message
			if err := json.Unmarshal([]byte(tt.in), &m); err != nil {
				t.Fatal(err)
			}
			if len(m.Content.Parts) != tt.parts || m.Content.Text() != tt.text {
				t.Fatalf("parts=%d text=%q, want %d %q", len(m.Content.Parts), m.Content.Text(), tt.parts, tt.text)
			}
		})
	}

	encode := []struct {
		name string
		in   Content
		want string
	}{
		{"single text part encodes to a string", TextContent("hi"), `"hi"`},
		{"empty string content round trips as a string", TextContent(""), `""`},
		{"multiple parts encode to an array", Content{Parts: []ContentPart{{Type: "text", Text: "a"}, {Type: "text", Text: "b"}}},
			`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`},
		{"cache_control part encodes to an array", Content{Parts: []ContentPart{{Type: "text", Text: "a", CacheControl: &CacheControl{Type: "ephemeral", TTL: "5m"}}}},
			`[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":"5m"}}]`},
		{"no parts encode to null", Content{}, `null`},
	}
	for _, tt := range encode {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tt.want {
				t.Fatalf("got %s, want %s", b, tt.want)
			}
		})
	}

	t.Run("non string non array content is an unsupported shape", func(t *testing.T) {
		var m Message
		err := json.Unmarshal([]byte(`{"role":"user","content":{"a":1}}`), &m)
		if !errors.Is(err, ErrUnsupportedShape) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMessageExtraRoundTrip(t *testing.T) {
	in := `{"role":"user","content":[{"type":"text","text":"hi","x_part":{"k":1}}],"x_msg":[1,2],"name":"bob"}`
	var m Message
	if err := json.Unmarshal([]byte(in), &m); err != nil {
		t.Fatal(err)
	}
	if string(m.Extra["x_msg"]) != "[1,2]" || m.Content.Parts[0].Extra["x_part"] == nil {
		t.Fatalf("extras not captured: %v / %v", m.Extra, m.Content.Parts[0].Extra)
	}
	if _, ok := m.Extra["name"]; ok {
		t.Fatal("known field leaked into Extra")
	}
	out1, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	out2, _ := json.Marshal(m)
	if !bytes.Equal(out1, out2) {
		t.Fatalf("output not deterministic:\n%s\n%s", out1, out2)
	}
	var back Message
	if err := json.Unmarshal(out1, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Extra["x_msg"]) != "[1,2]" || string(back.Content.Parts[0].Extra["x_part"]) != `{"k":1}` || back.Name != "bob" {
		t.Fatalf("round trip lost data: %s", out1)
	}

	t.Run("typed field wins over a conflicting Extra key", func(t *testing.T) {
		m := Message{Role: RoleUser, Content: TextContent("typed"), Extra: Extra{"role": json.RawMessage(`"assistant"`)}}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		// Keys are sorted when Extra is merged; the typed role "user" must win.
		if string(b) != `{"content":"typed","role":"user"}` {
			t.Fatalf("got %s", b)
		}
	})
}

func TestReasoningBlockRoundTripPreservesSignature(t *testing.T) {
	sig := "EqQBCkYIBRgCIkD/+Zk=//weird+base64/signature=="
	data := "Ojg4Ojg6+/=="
	m := Message{Role: RoleAssistant, Content: TextContent("x"), Reasoning: []ReasoningBlock{
		{Type: "thinking", Text: "t", Signature: sig},
		{Type: "redacted_thinking", Data: data},
	}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back Message
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Reasoning[0].Signature != sig || back.Reasoning[1].Data != data {
		t.Fatalf("signature or data changed: %+v", back.Reasoning)
	}
}

func TestCacheControlAndCitationsRoundTrip(t *testing.T) {
	start, end := 0, 5
	in := ContentPart{
		Type:         "text",
		Text:         "cited",
		CacheControl: &CacheControl{Type: "ephemeral", TTL: "1h"},
		Citations:    []Citation{{Type: "char_location", Title: "Doc", URL: "https://example.invalid/d", Text: "cited", Start: &start, End: &end}},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var back ContentPart
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	c := back.Citations[0]
	if back.CacheControl == nil || *back.CacheControl != *in.CacheControl ||
		c.Title != "Doc" || c.Text != "cited" || c.Start == nil || *c.Start != 0 || c.End == nil || *c.End != 5 {
		t.Fatalf("round trip lost data: %s", b)
	}
}
