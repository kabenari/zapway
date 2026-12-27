package canonical

import "reflect"

// ChatResponse is the internal non-streaming reply.
type ChatResponse struct {
	ID                string   `json:"id"`
	Object            string   `json:"object"` // "chat.completion"
	Created           int64    `json:"created"`
	Model             string   `json:"model"`
	Choices           []Choice `json:"choices"`
	Usage             *Usage   `json:"usage,omitempty"`
	SystemFingerprint string   `json:"system_fingerprint,omitempty"`
	// Extra holds unknown fields, passed through.
	Extra Extra `json:"-"`
}

type chatResponseAlias ChatResponse

var chatResponseFields = jsonFieldNames(reflect.TypeFor[ChatResponse]())

// UnmarshalJSON decodes a response and keeps unknown fields in Extra.
func (r *ChatResponse) UnmarshalJSON(b []byte) error {
	extra, err := decodeInto(b, (*chatResponseAlias)(r), chatResponseFields)
	if err != nil {
		return err
	}
	r.Extra = extra
	return nil
}

// MarshalJSON encodes a response, appending Extra keys the typed fields did not set.
func (r ChatResponse) MarshalJSON() ([]byte, error) {
	return encodeFrom(chatResponseAlias(r), r.Extra)
}

// Choice is one completion alternative.
type Choice struct {
	Index        int          `json:"index"`
	Message      Message      `json:"message"`
	FinishReason FinishReason `json:"finish_reason"`
}

// FinishReason says why a choice ended.
type FinishReason string

// Finish reasons.
const (
	FinishStop      FinishReason = "stop"
	FinishLength    FinishReason = "length"
	FinishToolCalls FinishReason = "tool_calls"
	// FinishContentFilter is what a streaming guardrail terminate ends with (D4).
	FinishContentFilter FinishReason = "content_filter"
)

// Usage carries the counters every cost and budget calculation reads. It is
// flat; adapters map the provider's nested wire shape in and out.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// CachedTokens counts prompt tokens served from the provider cache.
	CachedTokens int `json:"cached_tokens,omitempty"`
	// CacheCreationTokens counts prompt tokens written to the provider cache.
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	ReasoningTokens     int `json:"reasoning_tokens,omitempty"`
	// Characters and AudioMillis meter audio requests, which are not billed by
	// token: the characters spoken and the length of the audio transcribed.
	Characters  int   `json:"characters,omitempty"`
	AudioMillis int64 `json:"audio_millis,omitempty"`
}
