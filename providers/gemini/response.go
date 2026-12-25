package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

type wireCandidate struct {
	Index        *int         `json:"index"`
	Content      *wireContent `json:"content"`
	FinishReason string       `json:"finishReason"`
}

// wireResponse is a GenerateContentResponse; a stream frame has the same shape
// plus a possible top-level error.
type wireResponse struct {
	Candidates     []wireCandidate `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *wireUsage `json:"usageMetadata"`
	ModelVersion  string     `json:"modelVersion"`
	ResponseID    string     `json:"responseId"`
	Error         *struct{}  `json:"error"`
}

// toolCallID is the id the adapter gives the nth function call of a choice.
// Gemini returns no call ids; ids only need to be stable within one response.
func toolCallID(n int) string { return fmt.Sprintf("call_%d", n) }

// finishReason maps a Gemini finishReason. hasCall says the candidate holds a
// functionCall, which makes a plain STOP a tool_calls finish.
func finishReason(r string, hasCall bool) canonical.FinishReason {
	switch r {
	case "MAX_TOKENS":
		return canonical.FinishLength
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "LANGUAGE":
		return canonical.FinishContentFilter
	}
	if hasCall {
		return canonical.FinishToolCalls
	}
	return canonical.FinishStop // STOP, MALFORMED_FUNCTION_CALL, OTHER, unknown, absent
}

func compactArgs(raw json.RawMessage) (string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "{}", nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// decodeResponse maps a GenerateContentResponse to the canonical response.
func decodeResponse(raw []byte) (*canonical.ChatResponse, error) {
	var w wireResponse
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable response body"))
	}
	out := &canonical.ChatResponse{ID: w.ResponseID, Object: "chat.completion", Model: w.ModelVersion}
	if w.UsageMetadata != nil {
		out.Usage = w.UsageMetadata.canonical()
	}
	if len(w.Candidates) == 0 {
		if w.PromptFeedback == nil || w.PromptFeedback.BlockReason == "" {
			return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("response has no candidates"))
		}
		// A blocked prompt is a 200 that is really a refusal, not an error.
		out.Choices = []canonical.Choice{{Message: canonical.Message{Role: canonical.RoleAssistant}, FinishReason: canonical.FinishContentFilter}}
		return out, nil
	}
	for i, c := range w.Candidates {
		idx := i
		if c.Index != nil {
			idx = *c.Index
		}
		choice, err := decodeCandidate(c)
		if err != nil {
			return nil, err
		}
		choice.Index = idx
		out.Choices = append(out.Choices, choice)
	}
	return out, nil
}

func decodeCandidate(c wireCandidate) (canonical.Choice, error) {
	msg := canonical.Message{Role: canonical.RoleAssistant}
	var text strings.Builder
	if c.Content != nil {
		for _, p := range c.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				args, err := compactArgs(p.FunctionCall.Args)
				if err != nil {
					return canonical.Choice{}, gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable functionCall args"))
				}
				msg.ToolCalls = append(msg.ToolCalls, canonical.ToolCall{
					ID: toolCallID(len(msg.ToolCalls)), Type: "function",
					Function: canonical.ToolCallFunction{Name: p.FunctionCall.Name, Arguments: args},
				})
				if p.ThoughtSignature != "" {
					msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{Type: "reasoning", Data: p.ThoughtSignature})
				}
			case p.Thought:
				t := ""
				if p.Text != nil {
					t = *p.Text
				}
				msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{Type: "thinking", Text: t, Signature: p.ThoughtSignature})
			default:
				if p.Text != nil {
					text.WriteString(*p.Text)
				}
				if p.ThoughtSignature != "" {
					msg.Reasoning = append(msg.Reasoning, canonical.ReasoningBlock{Type: "reasoning", Data: p.ThoughtSignature})
				}
			}
		}
	}
	if text.Len() > 0 {
		msg.Content = canonical.TextContent(text.String())
	}
	return canonical.Choice{Message: msg, FinishReason: finishReason(c.FinishReason, len(msg.ToolCalls) > 0)}, nil
}
