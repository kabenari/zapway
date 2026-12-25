package bedrock

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

type cvResponse struct {
	Output struct {
		Message struct {
			Content []cvRespBlock `json:"content"`
		} `json:"message"`
	} `json:"output"`
	StopReason string        `json:"stopReason"`
	Usage      converseUsage `json:"usage"`
}

type cvRespBlock struct {
	Text    *string `json:"text"`
	ToolUse *struct {
		ToolUseID string          `json:"toolUseId"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	} `json:"toolUse"`
	ReasoningContent *cvReasoning `json:"reasoningContent"`
}

// finishReason maps a Converse stopReason. Anything unknown is "stop".
func finishReason(stop string) canonical.FinishReason {
	switch stop {
	case "max_tokens":
		return canonical.FinishLength
	case "tool_use":
		return canonical.FinishToolCalls
	case "content_filtered", "guardrail_intervened":
		return canonical.FinishContentFilter
	}
	return canonical.FinishStop // end_turn, stop_sequence, unknown
}

// decodeConverse maps a Converse reply to a canonical response. Unknown content
// blocks are ignored.
func decodeConverse(raw []byte, requestID, model string) (*canonical.ChatResponse, error) {
	var r cvResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable response body"))
	}
	msg := canonical.Message{Role: canonical.RoleAssistant}
	var text strings.Builder
	for _, b := range r.Output.Message.Content {
		switch {
		case b.Text != nil:
			text.WriteString(*b.Text)
		case b.ToolUse != nil:
			// Compact, so the arguments do not depend on the reply's whitespace.
			args := "{}"
			var compact bytes.Buffer
			if in := bytes.TrimSpace(b.ToolUse.Input); len(in) > 0 && !bytes.Equal(in, []byte("null")) && json.Compact(&compact, in) == nil {
				args = compact.String()
			}
			msg.ToolCalls = append(msg.ToolCalls, canonical.ToolCall{
				ID: b.ToolUse.ToolUseID, Type: "function",
				Function: canonical.ToolCallFunction{Name: b.ToolUse.Name, Arguments: args},
			})
		case b.ReasoningContent != nil:
			rc := b.ReasoningContent
			switch {
			case rc.ReasoningText != nil:
				msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{
					Type: "thinking", Text: rc.ReasoningText.Text, Signature: rc.ReasoningText.Signature,
				})
			case rc.RedactedContent != "":
				msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{Type: "redacted_thinking", Data: rc.RedactedContent})
			}
		}
	}
	if text.Len() > 0 {
		msg.Content = canonical.TextContent(text.String())
	}
	return &canonical.ChatResponse{
		ID:      requestID,
		Object:  "chat.completion",
		Model:   model,
		Choices: []canonical.Choice{{Index: 0, Message: msg, FinishReason: finishReason(r.StopReason)}},
		Usage:   r.Usage.canonical(),
	}, nil
}
