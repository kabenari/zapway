package canonical

import (
	"bytes"
	"encoding/json"
	"reflect"
)

// ChatRequest is the internal request every adapter accepts.
//
// A ChatRequest shared across fallback attempts must not be mutated by
// providers or the router; copy it before rewriting fields such as Model.
type ChatRequest struct {
	Model               string           `json:"model"` // as the caller sent it; slug parsing is the router's
	Messages            []Message        `json:"messages"`
	Stream              bool             `json:"stream,omitempty"`
	StreamOptions       *StreamOptions   `json:"stream_options,omitempty"`
	MaxTokens           *int             `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int             `json:"max_completion_tokens,omitempty"`
	Temperature         *float64         `json:"temperature,omitempty"`
	TopP                *float64         `json:"top_p,omitempty"`
	N                   *int             `json:"n,omitempty"`
	Seed                *int64           `json:"seed,omitempty"`
	PresencePenalty     *float64         `json:"presence_penalty,omitempty"`
	FrequencyPenalty    *float64         `json:"frequency_penalty,omitempty"`
	Stop                StringList       `json:"stop,omitempty"` // accepts "x" or ["x","y"]
	Tools               []Tool           `json:"tools,omitempty"`
	ToolChoice          json.RawMessage  `json:"tool_choice,omitempty"`
	ResponseFormat      json.RawMessage  `json:"response_format,omitempty"`
	Reasoning           *ReasoningConfig `json:"reasoning,omitempty"` // extension
	User                string           `json:"user,omitempty"`
	// Extra holds unknown fields, passed through.
	Extra Extra `json:"-"`
}

type chatRequestAlias ChatRequest

var chatRequestFields = jsonFieldNames(reflect.TypeFor[ChatRequest]())

// UnmarshalJSON decodes a request and keeps unknown fields in Extra.
func (r *ChatRequest) UnmarshalJSON(b []byte) error {
	extra, err := decodeInto(b, (*chatRequestAlias)(r), chatRequestFields)
	if err != nil {
		return err
	}
	r.Extra = extra
	return nil
}

// MarshalJSON encodes a request, appending Extra keys the typed fields did not set.
func (r ChatRequest) MarshalJSON() ([]byte, error) {
	return encodeFrom(chatRequestAlias(r), r.Extra)
}

// StreamOptions are the OpenAI streaming options.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

// ReasoningConfig asks for thinking: Effort ("low", "medium" or "high")
// and/or BudgetTokens.
type ReasoningConfig struct {
	Effort       string `json:"effort,omitempty"`
	BudgetTokens *int   `json:"budget_tokens,omitempty"`
}

// StringList is a JSON string or array of strings.
type StringList []string

// UnmarshalJSON accepts "x", ["x","y"] or null.
func (l *StringList) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return shapeErr(err)
		}
		*l = StringList{s}
		return nil
	}
	var ss []string
	if err := json.Unmarshal(b, &ss); err != nil {
		return shapeErr(err)
	}
	*l = ss
	return nil
}

// OutputLimit returns MaxCompletionTokens if set, else MaxTokens, else nil.
// Budget reservation (D3) uses it as the output bound.
func (r *ChatRequest) OutputLimit() *int {
	if r.MaxCompletionTokens != nil {
		return r.MaxCompletionTokens
	}
	return r.MaxTokens
}
