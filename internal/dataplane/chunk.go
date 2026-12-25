package dataplane

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/zapway/zapway/internal/canonical"
)

// chunkEncoder turns canonical stream events into OpenAI chat.completion.chunk
// JSON. One encoder serves one response.
type chunkEncoder struct {
	id      string // from EventStart, else the fallback id
	model   string // the caller's slug
	created int64
}

func newChunkEncoder(fallbackID, model string, created int64) *chunkEncoder {
	return &chunkEncoder{id: fallbackID, model: model, created: created}
}

type chunkWire struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []chunkCh    `json:"choices"`
	Usage   *rawUsageOut `json:"usage,omitempty"`
}

// rawUsageOut carries the pre-built nested usage object.
type rawUsageOut struct{ m map[string]any }

func (r *rawUsageOut) MarshalJSON() ([]byte, error) { return json.Marshal(r.m) }

type chunkCh struct {
	Index        int        `json:"index"`
	Delta        chunkDelta `json:"delta"`
	FinishReason *string    `json:"finish_reason"`
}

type chunkDelta struct {
	Role             string          `json:"role,omitempty"`
	Content          *string         `json:"content,omitempty"`
	ReasoningContent *string         `json:"reasoning_content,omitempty"`
	ToolCalls        []chunkToolCall `json:"tool_calls,omitempty"`
}

type chunkToolCall struct {
	Index    int           `json:"index"`
	ID       string        `json:"id,omitempty"`
	Type     string        `json:"type,omitempty"`
	Function chunkFunction `json:"function"`
}

type chunkFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// Encode returns the JSON of one chat.completion.chunk for ev, or nil for
// events that produce no frame (EventStart only records the id; EventUsage is
// held back by the caller and sent with UsageChunk).
func (e *chunkEncoder) Encode(ev canonical.Event) ([]byte, error) {
	switch ev.Type {
	case canonical.EventStart:
		if ev.ID != "" {
			e.id = ev.ID
		}
		return nil, nil
	case canonical.EventDelta:
		d := chunkDelta{Role: string(ev.Delta.Role)}
		if ev.Delta.Text != "" {
			s := ev.Delta.Text
			d.Content = &s
		}
		if ev.Delta.Reasoning != "" {
			s := ev.Delta.Reasoning
			d.ReasoningContent = &s
		}
		// ReasoningSignature has no slot on this surface and is dropped.
		if tc := ev.Delta.ToolCall; tc != nil {
			c := chunkToolCall{Index: tc.Index, ID: tc.ID, Function: chunkFunction{Name: tc.Name, Arguments: tc.Arguments}}
			if tc.ID != "" {
				c.Type = "function"
			}
			d.ToolCalls = []chunkToolCall{c}
		}
		if d.Role == "" && d.Content == nil && d.ReasoningContent == nil && d.ToolCalls == nil {
			return nil, nil // e.g. a signature-only delta
		}
		return e.marshal([]chunkCh{{Index: ev.Choice, Delta: d}}, nil)
	case canonical.EventFinish:
		fr := string(ev.FinishReason)
		return e.marshal([]chunkCh{{Index: ev.Choice, FinishReason: &fr}}, nil)
	default:
		return nil, nil
	}
}

// UsageChunk returns the final usage-only chunk (empty choices).
func (e *chunkEncoder) UsageChunk(u canonical.Usage) ([]byte, error) {
	return e.marshal([]chunkCh{}, &rawUsageOut{m: usageWire(u)})
}

func (e *chunkEncoder) marshal(ch []chunkCh, u *rawUsageOut) ([]byte, error) {
	return json.Marshal(chunkWire{
		ID: e.id, Object: "chat.completion.chunk", Created: e.created, Model: e.model,
		Choices: ch, Usage: u,
	})
}

// usageWire nests details the way OpenAI does. Details are omitted when zero.
func usageWire(u canonical.Usage) map[string]any {
	m := map[string]any{
		"prompt_tokens":     u.PromptTokens,
		"completion_tokens": u.CompletionTokens,
		"total_tokens":      u.TotalTokens,
	}
	if u.CachedTokens > 0 {
		m["prompt_tokens_details"] = map[string]any{"cached_tokens": u.CachedTokens}
	}
	if u.ReasoningTokens > 0 {
		m["completion_tokens_details"] = map[string]any{"reasoning_tokens": u.ReasoningTokens}
	}
	return m
}

// encodeChatResponse marshals resp with u as a nested OpenAI usage object.
// canonical.Usage marshals flat, so the response is marshalled without usage
// and the nested object is spliced in.
func encodeChatResponse(resp *canonical.ChatResponse, u canonical.Usage) ([]byte, error) {
	cp := *resp
	cp.Usage = nil
	b, err := json.Marshal(cp)
	if err != nil {
		return nil, err
	}
	ub, err := json.Marshal(usageWire(u))
	if err != nil {
		return nil, err
	}
	b = bytes.TrimRight(b, " \n\t")
	if len(b) == 0 || b[len(b)-1] != '}' {
		return nil, errors.New("dataplane: unexpected response encoding")
	}
	out := make([]byte, 0, len(b)+len(ub)+10)
	out = append(out, b[:len(b)-1]...)
	if len(b) > 2 { // not an empty object
		out = append(out, ',')
	}
	out = append(out, `"usage":`...)
	out = append(out, ub...)
	out = append(out, '}')
	return out, nil
}
