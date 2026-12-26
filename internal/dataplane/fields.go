package dataplane

import (
	"bytes"
	"encoding/json"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
)

// fieldSet names the request fields a surface forwards without the key's
// permission. None of them buys something the model's price does not cover.
type fieldSet map[string]bool

func fields(names ...string) fieldSet {
	s := make(fieldSet, len(names))
	for _, n := range names {
		s[n] = true
	}
	return s
}

// The chat and embeddings sets hold only fields beyond the canonical types,
// which are always forwarded. The native sets hold every top-level field.
var (
	chatFields = fields("logit_bias", "logprobs", "top_logprobs", "parallel_tool_calls",
		"reasoning_effort", "verbosity", "metadata", "store", "prediction", "functions", "function_call",
		"prompt_cache_key", "prompt_cache_retention", "safety_identifier",
		// common on OpenAI-compatible servers
		"top_k", "min_p", "repetition_penalty", "thinking", "chat_template_kwargs")
	embeddingFields = fields("input_type", "truncate", "truncation")
	messagesFields  = fields("model", "messages", "max_tokens", "system", "metadata", "stop_sequences", "stream",
		"temperature", "top_k", "top_p", "tools", "tool_choice", "thinking", "output_config",
		"cache_control", "context_management")
	responsesFields = fields("model", "input", "instructions", "max_output_tokens", "stream", "stream_options",
		"temperature", "top_p", "tools", "tool_choice", "parallel_tool_calls", "max_tool_calls", "reasoning",
		"text", "truncation", "include", "store", "metadata", "previous_response_id", "conversation", "prompt",
		"user", "safety_identifier", "prompt_cache_key", "prompt_cache_retention", "top_logprobs", "background")
)

// warnDropped tells the caller that some of its fields were not forwarded.
// Their names are caller text and are not repeated.
const warnDropped = "fields_dropped"

// filterExtra returns the entries of extra that may be forwarded. It never
// changes extra.
func (c *call) filterExtra(eff *policy.Effective, known fieldSet, extra map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	out := make(map[string]json.RawMessage, len(extra))
	for k, v := range extra {
		// Zero retention forbids the provider keeping content, permitted or not.
		retains := eff.ZeroRetention() && (k == "store" || k == "prompt_cache_retention")
		// "modalities" is harmless only when it asks for what is the default.
		textOnly := k == "modalities" && string(bytes.Join(bytes.Fields(v), nil)) == `["text"]`
		if !retains && (known[k] || textOnly || eff.AllowsField(k)) {
			out[k] = v
		}
	}
	dropped := len(out) != len(extra)
	if dropped && c.w.Header().Get(headerWarning) == "" {
		c.w.Header().Add(headerWarning, warnDropped)
	}
	return out, dropped
}

// filterChat returns req, or a copy without the fields that may not be
// forwarded.
func (c *call) filterChat(eff *policy.Effective, req *canonical.ChatRequest) *canonical.ChatRequest {
	extra, dropped := c.filterExtra(eff, chatFields, req.Extra)
	if !dropped {
		return req
	}
	out := *req
	out.Extra = extra
	return &out
}

// filterEmbeddings is filterChat for an embeddings request.
func (c *call) filterEmbeddings(eff *policy.Effective, req *canonical.EmbeddingRequest) *canonical.EmbeddingRequest {
	extra, dropped := c.filterExtra(eff, embeddingFields, req.Extra)
	if !dropped {
		return req
	}
	out := *req
	out.Extra = extra
	return &out
}

// filterBody is filterChat for a native-surface body. A body with nothing to
// drop is returned byte for byte.
func (c *call) filterBody(eff *policy.Effective, s canonical.Surface, body []byte) ([]byte, error) {
	known := messagesFields
	if s == canonical.SurfaceResponses {
		known = responsesFields
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, err
	}
	kept, dropped := c.filterExtra(eff, known, all)
	if !dropped {
		return body, nil
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(kept); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}
