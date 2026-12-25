package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

type wireUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

type wireCitation struct {
	Type       string `json:"type"`
	CitedText  string `json:"cited_text"`
	Title      string `json:"document_title"`
	URL        string `json:"url"`
	StartIndex *int   `json:"start_char_index"`
	EndIndex   *int   `json:"end_char_index"`
}

type wireResponseBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Citations []wireCitation  `json:"citations"`
}

type wireResponse struct {
	ID         string              `json:"id"`
	Type       string              `json:"type"`
	Model      string              `json:"model"`
	Content    []wireResponseBlock `json:"content"`
	StopReason string              `json:"stop_reason"`
	Usage      wireUsage           `json:"usage"`
}

// finishReason maps an Anthropic stop_reason to the canonical finish reason.
func finishReason(stop string) canonical.FinishReason {
	switch stop {
	case "max_tokens", "model_context_window_exceeded":
		return canonical.FinishLength
	case "tool_use":
		return canonical.FinishToolCalls
	case "refusal":
		return canonical.FinishContentFilter
	default: // end_turn, stop_sequence, pause_turn and anything new
		return canonical.FinishStop
	}
}

func citations(in []wireCitation) []canonical.Citation {
	if len(in) == 0 {
		return nil
	}
	out := make([]canonical.Citation, 0, len(in))
	for _, c := range in {
		out = append(out, canonical.Citation{Type: c.Type, Title: c.Title, URL: c.URL, Text: c.CitedText, Start: c.StartIndex, End: c.EndIndex})
	}
	return out
}

// decodeResponse maps a Messages API reply to the canonical response.
func decodeResponse(raw []byte) (*canonical.ChatResponse, error) {
	var w wireResponse
	if err := json.Unmarshal(raw, &w); err != nil || w.Type != "message" {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable response body"))
	}
	msg := canonical.Message{Role: canonical.RoleAssistant}
	var text strings.Builder
	var cites []canonical.Citation
	for i, b := range w.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
			cites = append(cites, citations(b.Citations)...)
		case "thinking":
			msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{Type: "thinking", Text: b.Thinking, Signature: b.Signature})
		case "redacted_thinking":
			msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{Type: "redacted_thinking", Data: b.Data})
		case "tool_use":
			args := "{}"
			if len(b.Input) > 0 {
				var buf strings.Builder
				if err := compactInto(&buf, b.Input); err != nil {
					return nil, gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("content[%d]: undecodable tool input", i))
				}
				args = buf.String()
			}
			msg.ToolCalls = append(msg.ToolCalls, canonical.ToolCall{
				ID: b.ID, Type: "function", Function: canonical.ToolCallFunction{Name: b.Name, Arguments: args},
			})
		}
	}
	if text.Len() > 0 {
		part := canonical.ContentPart{Type: "text", Text: text.String(), Citations: cites}
		msg.Content = canonical.Content{Parts: []canonical.ContentPart{part}}
	}
	return &canonical.ChatResponse{
		ID:      w.ID,
		Object:  "chat.completion",
		Model:   w.Model,
		Choices: []canonical.Choice{{Index: 0, Message: msg, FinishReason: finishReason(w.StopReason)}},
		Usage:   w.Usage.canonical(),
	}, nil
}

func compactInto(b *strings.Builder, raw json.RawMessage) error {
	var v json.RawMessage
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b.Write(out)
	return nil
}
