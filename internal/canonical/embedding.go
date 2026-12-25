package canonical

import (
	"bytes"
	"encoding/json"
	"reflect"
)

// EmbeddingInputKind is the shape of the "input" field of an embeddings request.
type EmbeddingInputKind uint8

// EmbeddingInputKind values.
const (
	// InputText is a single string.
	InputText EmbeddingInputKind = iota + 1
	// InputTexts is an array of strings.
	InputTexts
	// InputTokens is one array of token ids.
	InputTokens
	// InputTokenBatches is an array of token-id arrays.
	InputTokenBatches
)

// MaxEmbeddingItems is OpenAI's documented per-request input limit.
const MaxEmbeddingItems = 2048

// EmbeddingInputError is a validation failure of the "input" field. Its text is
// a fixed string and never contains input content, so it is safe to return to
// the caller.
type EmbeddingInputError string

// Error implements error.
func (e EmbeddingInputError) Error() string { return string(e) }

const (
	errInputRequired EmbeddingInputError = "'input' is required."
	errInputShape    EmbeddingInputError = "'input' must be a string, an array of strings, an array of integers or an array of integer arrays."
	errInputEmpty    EmbeddingInputError = "'input' must not contain an empty string or an empty array."
	errInputTooMany  EmbeddingInputError = "'input' must contain at most 2048 items."
)

// EmbeddingInput is the validated "input" field. The original JSON is kept
// verbatim and is what MarshalJSON writes, so the upstream sees exactly what the
// caller sent.
type EmbeddingInput struct {
	raw                      json.RawMessage
	kind                     EmbeddingInputKind
	items, textBytes, tokens int
}

// UnmarshalJSON validates the shape and counts items, text bytes and tokens.
func (in *EmbeddingInput) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	var next EmbeddingInput
	if err := next.scan(b); err != nil {
		return err
	}
	next.raw = bytes.Clone(b)
	*in = next
	return nil
}

func (in *EmbeddingInput) scan(b []byte) error {
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return errInputRequired
	}
	switch b[0] {
	case '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return errInputShape
		}
		if s == "" {
			return errInputEmpty
		}
		in.kind, in.items, in.textBytes = InputText, 1, len(s)
		return nil
	case '[':
	default:
		return errInputShape
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(b, &elems); err != nil {
		return errInputShape
	}
	if len(elems) == 0 {
		return errInputEmpty
	}
	switch elems[0][0] {
	case '"':
		if len(elems) > MaxEmbeddingItems {
			return errInputTooMany
		}
		for _, e := range elems {
			var s string
			if len(e) == 0 || e[0] != '"' || json.Unmarshal(e, &s) != nil {
				return errInputShape
			}
			if s == "" {
				return errInputEmpty
			}
			in.textBytes += len(s)
		}
		in.kind, in.items = InputTexts, len(elems)
		return nil
	case '[':
		if len(elems) > MaxEmbeddingItems {
			return errInputTooMany
		}
		for _, e := range elems {
			if len(e) == 0 || e[0] != '[' {
				return errInputShape
			}
			n, err := countTokens(e)
			if err != nil {
				return err
			}
			in.tokens += n
		}
		in.kind, in.items = InputTokenBatches, len(elems)
		return nil
	default:
		n, err := countTokens(b)
		if err != nil {
			return err
		}
		in.kind, in.items, in.tokens = InputTokens, 1, n
		return nil
	}
}

// countTokens validates a JSON array of integers and returns its length.
func countTokens(b []byte) (int, error) {
	var ids []json.Number
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&ids); err != nil {
		return 0, errInputShape
	}
	if len(ids) == 0 {
		return 0, errInputEmpty
	}
	for _, n := range ids {
		if _, err := n.Int64(); err != nil {
			return 0, errInputShape
		}
	}
	return len(ids), nil
}

// MarshalJSON writes the original input bytes.
func (in EmbeddingInput) MarshalJSON() ([]byte, error) {
	if len(in.raw) == 0 {
		return []byte("null"), nil
	}
	return in.raw, nil
}

// Kind reports the shape of the input; 0 for a zero value.
func (in EmbeddingInput) Kind() EmbeddingInputKind { return in.kind }

// Items is the number of vectors the reply must hold.
func (in EmbeddingInput) Items() int { return in.items }

// TextBytes is the sum of text bytes; 0 for token inputs.
func (in EmbeddingInput) TextBytes() int { return in.textBytes }

// Tokens is the sum of token ids supplied; 0 for text inputs.
func (in EmbeddingInput) Tokens() int { return in.tokens }

// EmbeddingRequest is the internal embeddings request. A request shared across
// fallback attempts must not be mutated; copy it before rewriting Model.
type EmbeddingRequest struct {
	Model          string         `json:"model"`
	Input          EmbeddingInput `json:"input"`
	EncodingFormat string         `json:"encoding_format,omitempty"` // "float" (default) or "base64"
	Dimensions     *int           `json:"dimensions,omitempty"`
	User           string         `json:"user,omitempty"`
	// Extra holds unknown fields (input_type, truncate, ...), passed through.
	Extra Extra `json:"-"`
}

type embeddingRequestAlias EmbeddingRequest

var embeddingRequestFields = jsonFieldNames(reflect.TypeFor[EmbeddingRequest]())

// UnmarshalJSON decodes a request, keeps unknown fields in Extra and requires a
// valid "input".
func (r *EmbeddingRequest) UnmarshalJSON(b []byte) error {
	extra, err := decodeInto(b, (*embeddingRequestAlias)(r), embeddingRequestFields)
	if err != nil {
		return err
	}
	if r.Input.kind == 0 {
		return errInputRequired
	}
	r.Extra = extra
	return nil
}

// MarshalJSON encodes a request, appending Extra keys the typed fields did not set.
func (r EmbeddingRequest) MarshalJSON() ([]byte, error) {
	return encodeFrom(embeddingRequestAlias(r), r.Extra)
}

// EmbeddingResponse is one embeddings reply.
type EmbeddingResponse struct {
	Object string          `json:"object"` // "list"
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  *Usage          `json:"usage,omitempty"` // PromptTokens and TotalTokens only
}

// EmbeddingData is one vector. Embedding is the upstream JSON verbatim: a float
// array, or a base64 string when encoding_format is "base64".
type EmbeddingData struct {
	Object    string          `json:"object"` // "embedding"
	Index     int             `json:"index"`
	Embedding json.RawMessage `json:"embedding"`
}
