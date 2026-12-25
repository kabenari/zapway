package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Errors returned by the content-view extractors. Callers must treat any of
// them as "view unavailable" and fail closed: a guardrail must not be skipped
// silently because extraction failed.
var (
	// ErrInvalidBody means the body is not JSON, or not a JSON object.
	ErrInvalidBody = errors.New("canonical: invalid body")
	// ErrUnsupportedShape means a known field has an unexpected JSON type.
	ErrUnsupportedShape = errors.New("canonical: unsupported shape")
	// ErrUnknownSurface means the Surface is not one of the defined constants.
	ErrUnknownSurface = errors.New("canonical: unknown surface")
)

// ContentView is the text of a conversation with all structure removed except
// who said what. Guardrails and cache keys read it instead of any wire format.
//
// The view is lossy by design: two requests that differ only in an image or in
// tool-call arguments have the same text. Opaque records what was skipped so
// consumers can tell that a view is incomplete.
type ContentView struct {
	Messages []ViewMessage
	// Opaque lists, in order, the kind of every non-text item that was skipped
	// ("image_url", "thinking", "tool_call", "tool_use", "function_call", ...).
	Opaque []string
}

// ViewMessage is one message of a ContentView.
type ViewMessage struct {
	Role  Role     // system | user | assistant | tool; "developer" is normalised to system
	Parts []string // text parts in order; empty strings are dropped
}

// Text returns the parts joined with "\n".
func (m ViewMessage) Text() string { return strings.Join(m.Parts, "\n") }

// Text returns all messages' text joined with "\n" (for regex-style guardrails).
func (v ContentView) Text() string {
	texts := make([]string, 0, len(v.Messages))
	for _, m := range v.Messages {
		texts = append(texts, m.Text())
	}
	return strings.Join(texts, "\n")
}

// viewBuilder accumulates a ContentView.
type viewBuilder struct{ v ContentView }

func normRole(r Role) Role {
	if r == RoleDeveloper {
		return RoleSystem
	}
	return r
}

// emit appends a message when it has text; empty messages are dropped.
func (b *viewBuilder) emit(role Role, parts []string) {
	if len(parts) == 0 {
		return
	}
	b.v.Messages = append(b.v.Messages, ViewMessage{Role: normRole(role), Parts: parts})
}

func (b *viewBuilder) opaque(kind string) {
	if kind == "" {
		kind = "unknown"
	}
	b.v.Opaque = append(b.v.Opaque, kind)
}

// ViewFromChat extracts the view of a canonical request. A nil request gives
// an empty view.
func ViewFromChat(req *ChatRequest) ContentView {
	if req == nil {
		return ContentView{}
	}
	var b viewBuilder
	for i := range req.Messages {
		b.chatMessage(&req.Messages[i])
	}
	return b.v
}

// ViewFromChatResponse extracts the assistant text of a canonical response:
// one ViewMessage per choice that has text, in index order.
func ViewFromChatResponse(resp *ChatResponse) ContentView {
	if resp == nil {
		return ContentView{}
	}
	choices := slices.Clone(resp.Choices)
	slices.SortStableFunc(choices, func(a, c Choice) int { return a.Index - c.Index })
	var b viewBuilder
	for i := range choices {
		b.chatMessage(&choices[i].Message)
	}
	return b.v
}

func (b *viewBuilder) chatMessage(m *Message) {
	var parts []string
	for _, p := range m.Content.Parts {
		if p.Type == "text" || p.Type == "" {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
			continue
		}
		b.opaque(p.Type)
	}
	for range m.ToolCalls {
		b.opaque("tool_call")
	}
	for range m.Reasoning {
		b.opaque("reasoning")
	}
	b.emit(m.Role, parts)
}

// ViewFromBody extracts the view of a raw request body without building
// canonical types for the native shapes: the native path (D1) calls this on the
// bytes it forwards. Errors wrap ErrInvalidBody, ErrUnsupportedShape or
// ErrUnknownSurface.
func ViewFromBody(s Surface, body []byte) (ContentView, error) {
	switch s {
	case SurfaceChatCompletions:
		var req ChatRequest
		if err := decodeObject(body, &req); err != nil {
			return ContentView{}, err
		}
		return ViewFromChat(&req), nil
	case SurfaceMessages:
		return viewFromMessagesBody(body)
	case SurfaceResponses:
		return viewFromResponsesBody(body)
	default:
		return ContentView{}, fmt.Errorf("%w: %q", ErrUnknownSurface, s)
	}
}

// ViewFromResponseBody is the response-side counterpart of ViewFromBody, for
// non-streaming native responses.
func ViewFromResponseBody(s Surface, body []byte) (ContentView, error) {
	switch s {
	case SurfaceChatCompletions:
		var resp ChatResponse
		if err := decodeObject(body, &resp); err != nil {
			return ContentView{}, err
		}
		return ViewFromChatResponse(&resp), nil
	case SurfaceMessages:
		return viewFromMessagesResponseBody(body)
	case SurfaceResponses:
		return viewFromResponsesResponseBody(body)
	default:
		return ContentView{}, fmt.Errorf("%w: %q", ErrUnknownSurface, s)
	}
}

// decodeObject unmarshals a JSON object into v. It maps a non-object or a JSON
// syntax error to ErrInvalidBody and a type mismatch to ErrUnsupportedShape.
func decodeObject(body []byte, v any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: not a JSON object", ErrInvalidBody)
	}
	if err := json.Unmarshal(trimmed, v); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return fmt.Errorf("%w: %w", ErrInvalidBody, err)
		}
		return shapeErr(err)
	}
	return nil
}

// decodeBlock unmarshals one block or item that must be a JSON object.
func decodeBlock(raw json.RawMessage, v any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: block is not an object", ErrUnsupportedShape)
	}
	if err := json.Unmarshal(trimmed, v); err != nil {
		return shapeErr(err)
	}
	return nil
}

// rawKind reports the JSON kind of raw: 's' string, 'a' array, 'n' null or
// empty, 'o' anything else.
func rawKind(raw json.RawMessage) byte {
	t := bytes.TrimSpace(raw)
	switch {
	case len(t) == 0 || bytes.Equal(t, []byte("null")):
		return 'n'
	case t[0] == '"':
		return 's'
	case t[0] == '[':
		return 'a'
	default:
		return 'o'
	}
}

func rawString(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", shapeErr(err)
	}
	return s, nil
}

func rawArray(raw json.RawMessage) ([]json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, shapeErr(err)
	}
	return items, nil
}
