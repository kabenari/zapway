package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Role is a message author role in the canonical schema.
type Role string

// Message roles.
const (
	RoleSystem Role = "system"
	// RoleDeveloper is accepted on input; the content view normalises it to system.
	RoleDeveloper Role = "developer"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message is one chat turn.
type Message struct {
	Role       Role       `json:"role"`
	Content    Content    `json:"content"`
	Name       string     `json:"name,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Reasoning holds thinking blocks with their signatures, so a multi-turn
	// exchange can be replayed to a provider that needs them (D1). Extension.
	Reasoning []ReasoningBlock `json:"reasoning_blocks,omitempty"`
	// Extra holds unknown fields, passed through.
	Extra Extra `json:"-"`
}

type messageAlias Message

var messageFields = jsonFieldNames(reflect.TypeFor[Message]())

// UnmarshalJSON decodes a message and keeps unknown fields in Extra.
func (m *Message) UnmarshalJSON(b []byte) error {
	extra, err := decodeInto(b, (*messageAlias)(m), messageFields)
	if err != nil {
		return err
	}
	m.Extra = extra
	return nil
}

// MarshalJSON encodes a message, appending Extra keys the typed fields did not set.
func (m Message) MarshalJSON() ([]byte, error) {
	return encodeFrom(messageAlias(m), m.Extra)
}

// Content is a message body: a plain string or an array of parts.
// JSON forms: "hi", an array of typed parts, or null. A single plain text
// part marshals back to a string.
type Content struct{ Parts []ContentPart }

// TextContent returns a Content holding one plain text part.
func TextContent(s string) Content {
	return Content{Parts: []ContentPart{{Type: "text", Text: s}}}
}

// Text returns the text parts joined with "\n". Non-text parts are skipped.
func (c Content) Text() string {
	var texts []string
	for _, p := range c.Parts {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// MarshalJSON encodes a lone plain text part as a string, no parts as null and
// anything else as an array.
func (c Content) MarshalJSON() ([]byte, error) {
	if c.Parts == nil {
		return []byte("null"), nil
	}
	if len(c.Parts) == 1 {
		p := c.Parts[0]
		if p.Type == "text" && p.CacheControl == nil && len(p.Citations) == 0 && len(p.Extra) == 0 && p.ImageURL == nil {
			return json.Marshal(p.Text)
		}
	}
	return json.Marshal(c.Parts)
}

// UnmarshalJSON accepts a string, an array of parts or null. Any other JSON
// type returns an error wrapping ErrUnsupportedShape.
func (c *Content) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0 || bytes.Equal(b, []byte("null")):
		c.Parts = nil
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return shapeErr(err)
		}
		*c = TextContent(s)
	case b[0] == '[':
		parts := []ContentPart{}
		if err := json.Unmarshal(b, &parts); err != nil {
			return shapeErr(err)
		}
		c.Parts = parts
	default:
		return fmt.Errorf("%w: content must be a string or an array", ErrUnsupportedShape)
	}
	return nil
}

// shapeErr wraps err in ErrUnsupportedShape unless it already is one.
func shapeErr(err error) error {
	if errors.Is(err, ErrUnsupportedShape) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnsupportedShape, err)
}

// ContentPart is one typed piece of content. Type is "text", "image_url",
// "input_audio", "file" or any provider-specific value (fields kept in Extra).
type ContentPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text,omitempty"`
	ImageURL     *ImageURL     `json:"image_url,omitempty"`
	CacheControl *CacheControl `json:"cache_control,omitempty"` // extension
	Citations    []Citation    `json:"citations,omitempty"`     // extension
	Extra        Extra         `json:"-"`
}

type contentPartAlias ContentPart

var contentPartFields = jsonFieldNames(reflect.TypeFor[ContentPart]())

// UnmarshalJSON decodes a part and keeps unknown fields in Extra.
func (p *ContentPart) UnmarshalJSON(b []byte) error {
	extra, err := decodeInto(b, (*contentPartAlias)(p), contentPartFields)
	if err != nil {
		return shapeErr(err)
	}
	p.Extra = extra
	return nil
}

// MarshalJSON encodes a part, appending Extra keys the typed fields did not set.
func (p ContentPart) MarshalJSON() ([]byte, error) {
	return encodeFrom(contentPartAlias(p), p.Extra)
}

// ImageURL is the payload of an image_url part.
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// CacheControl is a provider prompt-cache hint ({"type":"ephemeral","ttl":"5m"}).
type CacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

// Citation is a source reference attached to generated text.
type Citation struct {
	Type  string `json:"type,omitempty"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url,omitempty"`
	Text  string `json:"cited_text,omitempty"`
	// Start and End are character offsets into the cited text.
	Start *int `json:"start_index,omitempty"`
	End   *int `json:"end_index,omitempty"`
}

// ReasoningBlock is a thinking block. Signature and Data (an encrypted or
// redacted payload) must round-trip byte for byte (D1).
type ReasoningBlock struct {
	Type      string `json:"type"` // "thinking" | "redacted_thinking" | "reasoning"
	Text      string `json:"text,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// Tool declares a callable tool.
type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

// ToolFunction describes a function tool. Parameters is a JSON Schema, kept raw.
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

// ToolCall is a model-requested tool invocation.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"` // "function"
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction names the function and carries its arguments.
type ToolCallFunction struct {
	Name string `json:"name"`
	// Arguments is a JSON string, as in the OpenAI schema.
	Arguments string `json:"arguments"`
}
