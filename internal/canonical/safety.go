package canonical

import (
	"encoding/json"
	"errors"
	"strings"
)

// UnsafeReason says why a request cannot be translated to another surface
// without loss (D1). The empty string means translation is safe.
type UnsafeReason string

// Reasons a request is translation-unsafe.
const (
	UnsafeNone               UnsafeReason = ""
	UnsafeSignedThinking     UnsafeReason = "signed_thinking"
	UnsafeServerTool         UnsafeReason = "server_tool"
	UnsafeEncryptedReasoning UnsafeReason = "encrypted_reasoning"
	// UnsafePreviousResponse covers previous_response_id and every other
	// reference to state the provider holds.
	UnsafePreviousResponse UnsafeReason = "previous_response_id"
)

// TranslationUnsafe inspects a raw request body of surface s. Top-level keys
// are matched exactly, as the upstream matches them. Chat Completions is the
// canonical form, so it is always safe. Errors wrap ErrInvalidBody,
// ErrUnsupportedShape or ErrUnknownSurface; the caller must then fail closed.
func TranslationUnsafe(s Surface, body []byte) (UnsafeReason, error) {
	if s == SurfaceChatCompletions {
		return UnsafeNone, nil
	}
	if s != SurfaceMessages && s != SurfaceResponses {
		return UnsafeNone, ErrUnknownSurface
	}
	var top map[string]json.RawMessage
	if err := decodeObject(body, &top); err != nil {
		return UnsafeNone, err
	}
	if s == SurfaceMessages {
		return messagesUnsafe(top)
	}
	return responsesUnsafe(top)
}

// present reports whether raw is a value other than null, "" or [].
func present(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", `""`, "[]":
		return false
	}
	return true
}

// objects decodes raw, which must be null or an array of objects, into T.
func objects[T any](raw json.RawMessage) ([]T, error) {
	switch rawKind(raw) {
	case 'n':
		return nil, nil
	case 'a':
	default:
		return nil, shapeErr(errors.New("expected an array"))
	}
	items, err := rawArray(raw)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(items))
	for i, it := range items {
		if err := decodeBlock(it, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type typed struct {
	Type string `json:"type"`
}

func messagesUnsafe(top map[string]json.RawMessage) (UnsafeReason, error) {
	if present(top["mcp_servers"]) {
		return UnsafeServerTool, nil
	}
	tools, err := objects[typed](top["tools"])
	if err != nil {
		return UnsafeNone, err
	}
	for _, t := range tools {
		// A client tool has no type, or "custom". Every other type is defined by
		// the provider and has no canonical form.
		if t.Type != "" && t.Type != "custom" {
			return UnsafeServerTool, nil
		}
	}
	msgs, err := objects[struct {
		Content json.RawMessage `json:"content"`
	}](top["messages"])
	if err != nil {
		return UnsafeNone, err
	}
	for _, m := range msgs {
		if rawKind(m.Content) != 'a' {
			continue
		}
		blocks, err := objects[struct {
			Type      string `json:"type"`
			Signature string `json:"signature"`
		}](m.Content)
		if err != nil {
			return UnsafeNone, err
		}
		for _, b := range blocks {
			switch {
			case b.Type == "redacted_thinking", b.Type == "thinking" && b.Signature != "":
				return UnsafeSignedThinking, nil
			case b.Type == "server_tool_use", b.Type == "mcp_tool_use", b.Type == "container_upload",
				b.Type != "tool_result" && strings.HasSuffix(b.Type, "_tool_result"):
				return UnsafeServerTool, nil
			}
		}
	}
	return UnsafeNone, nil
}

func responsesUnsafe(top map[string]json.RawMessage) (UnsafeReason, error) {
	if present(top["previous_response_id"]) || present(top["conversation"]) {
		return UnsafePreviousResponse, nil
	}
	tools, err := objects[typed](top["tools"])
	if err != nil {
		return UnsafeNone, err
	}
	for _, t := range tools {
		if t.Type != "function" {
			return UnsafeServerTool, nil
		}
	}
	input := top["input"]
	if rawKind(input) != 'a' {
		return UnsafeNone, nil
	}
	items, err := objects[struct {
		Type      string `json:"type"`
		Encrypted string `json:"encrypted_content"`
	}](input)
	if err != nil {
		return UnsafeNone, err
	}
	for _, it := range items {
		switch {
		case it.Type == "reasoning" || it.Encrypted != "":
			return UnsafeEncryptedReasoning, nil
		case it.Type == "item_reference":
			return UnsafePreviousResponse, nil
		case strings.HasPrefix(it.Type, "mcp_"),
			it.Type != "function_call" && strings.HasSuffix(it.Type, "_call"),
			it.Type != "function_call_output" && strings.HasSuffix(it.Type, "_call_output"):
			return UnsafeServerTool, nil
		}
	}
	return UnsafeNone, nil
}
