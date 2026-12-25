package openaicompat

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// buildRequest returns the JSON body for one upstream call. It never mutates
// req: messages and parts are copied only when something is stripped.
func buildRequest(req *canonical.ChatRequest, stream bool, s settings) ([]byte, error) {
	w := *req

	limit := req.OutputLimit()
	w.MaxTokens, w.MaxCompletionTokens = nil, nil
	if limit != nil {
		if s.MaxTokensParam == ParamMaxCompletionTokens {
			w.MaxCompletionTokens = limit
		} else {
			w.MaxTokens = limit
		}
	}

	w.Stream = stream
	w.StreamOptions = nil
	if stream && s.StreamUsage {
		w.StreamOptions = &canonical.StreamOptions{IncludeUsage: true}
	}

	w.Reasoning = nil
	if r := req.Reasoning; r != nil && r.Effort != "" {
		if _, set := req.Extra["reasoning_effort"]; !set {
			effort, err := json.Marshal(r.Effort)
			if err != nil {
				return nil, fmt.Errorf("encode reasoning effort: %w", err)
			}
			extra := make(canonical.Extra, len(req.Extra)+1)
			maps.Copy(extra, req.Extra)
			extra["reasoning_effort"] = effort
			w.Extra = extra
		}
	}

	w.Messages = stripMessages(req.Messages)
	return json.Marshal(w)
}

func partNeedsStrip(p canonical.ContentPart) bool {
	return p.CacheControl != nil || len(p.Citations) > 0
}

// stripMessages removes what OpenAI Chat has no slot for. It returns msgs
// itself when nothing changes, and otherwise a copy.
func stripMessages(msgs []canonical.Message) []canonical.Message {
	var out []canonical.Message
	for i, m := range msgs {
		if len(m.Reasoning) == 0 && !slices.ContainsFunc(m.Content.Parts, partNeedsStrip) {
			continue
		}
		if out == nil {
			out = slices.Clone(msgs)
		}
		m.Reasoning = nil
		if slices.ContainsFunc(m.Content.Parts, partNeedsStrip) {
			parts := slices.Clone(m.Content.Parts)
			for j := range parts {
				parts[j].CacheControl = nil
				parts[j].Citations = nil
			}
			m.Content = canonical.Content{Parts: parts}
		}
		out[i] = m
	}
	if out == nil {
		return msgs
	}
	return out
}

// wireUsage is OpenAI's nested usage shape.
type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	PromptDetails    *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// canonical flattens the nested usage. A missing total becomes prompt plus
// completion.
func (w *wireUsage) canonical() *canonical.Usage {
	if w == nil {
		return nil
	}
	u := &canonical.Usage{
		PromptTokens:     w.PromptTokens,
		CompletionTokens: w.CompletionTokens,
		TotalTokens:      w.TotalTokens,
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	if w.PromptDetails != nil {
		u.CachedTokens = w.PromptDetails.CachedTokens
	}
	if w.CompletionDetails != nil {
		u.ReasoningTokens = w.CompletionDetails.ReasoningTokens
	}
	return u
}

// normaliseFinish maps the legacy function_call finish reason to tool_calls.
func normaliseFinish(f canonical.FinishReason) canonical.FinishReason {
	if f == "function_call" {
		return canonical.FinishToolCalls
	}
	return f
}

// takeReasoning removes a string reasoning_content or reasoning entry from
// extra and returns its text. reasoning_content wins when both are present.
func takeReasoning(m *canonical.Message) string {
	var text string
	for _, key := range []string{"reasoning_content", "reasoning"} {
		raw, ok := m.Extra[key]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			continue // not a string: leave it alone
		}
		delete(m.Extra, key)
		if text == "" {
			text = s
		}
	}
	if len(m.Extra) == 0 {
		m.Extra = nil
	}
	return text
}

// decodeResponse turns an upstream success body into the canonical response.
func decodeResponse(body []byte) (*canonical.ChatResponse, error) {
	var resp canonical.ChatResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("decode response: %w", err))
	}
	if resp.Choices == nil && resp.ID == "" && resp.Model == "" && resp.Usage == nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, errors.New("decode response: not a chat completion"))
	}
	var env struct {
		Usage *wireUsage `json:"usage"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("decode usage: %w", err))
	}
	resp.Usage = env.Usage.canonical()
	if resp.Object == "" {
		resp.Object = "chat.completion"
	}
	for i := range resp.Choices {
		c := &resp.Choices[i]
		c.FinishReason = normaliseFinish(c.FinishReason)
		if text := takeReasoning(&c.Message); text != "" {
			c.Message.Reasoning = append(c.Message.Reasoning, canonical.ReasoningBlock{Type: "thinking", Text: text})
		}
		for j := range c.Message.ToolCalls {
			if c.Message.ToolCalls[j].Type == "" {
				c.Message.ToolCalls[j].Type = "function"
			}
		}
	}
	return &resp, nil
}
