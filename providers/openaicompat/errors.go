package openaicompat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/zapway/zapway/pkg/gwerr"
)

// unparseableMessage replaces the message when an error body cannot be read.
// The raw body is never copied into an error, because providers can echo
// prompt text.
const unparseableMessage = "unparseable upstream error body"

// flexCode is an error code that may be a JSON string, a number or null.
type flexCode string

func (c *flexCode) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0, bytes.Equal(b, []byte("null")):
		*c = ""
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*c = flexCode(s)
	case b[0] == '-' || (b[0] >= '0' && b[0] <= '9'):
		*c = flexCode(b)
	default:
		*c = ""
	}
	return nil
}

// envelope is a parsed error body.
type envelope struct {
	Code, Type, Message string
}

// effectiveCode is the code, or the type when the code is empty.
func (e envelope) effectiveCode() string {
	if e.Code != "" {
		return e.Code
	}
	return e.Type
}

type envelopeBody struct {
	Message string   `json:"message"`
	Type    string   `json:"type"`
	Code    flexCode `json:"code"`
}

// parseEnvelope reads the three shapes OpenAI-style servers use:
// {"error":{...}}, {"error":"text"} and a top-level {"message","type","code"}.
// ok is false when body is none of them.
func parseEnvelope(body []byte) (env envelope, ok bool) {
	var top struct {
		Error json.RawMessage `json:"error"`
		envelopeBody
	}
	if err := json.Unmarshal(body, &top); err != nil {
		return envelope{}, false
	}
	raw := bytes.TrimSpace(top.Error)
	switch {
	case len(raw) > 0 && raw[0] == '{':
		var inner envelopeBody
		if err := json.Unmarshal(raw, &inner); err != nil {
			return envelope{}, false
		}
		return envelope{Code: string(inner.Code), Type: inner.Type, Message: inner.Message}, true
	case len(raw) > 0 && raw[0] == '"':
		var msg string
		if err := json.Unmarshal(raw, &msg); err != nil {
			return envelope{}, false
		}
		return envelope{Message: msg}, true
	}
	if top.Message == "" && top.Type == "" && top.Code == "" {
		return envelope{}, false
	}
	return envelope{Code: string(top.Code), Type: top.Type, Message: top.Message}, true
}

// DefaultMapError normalises an OpenAI-style error reply. The status table in
// gwerr.FromStatus decides the kind; the body only supplies code and message.
//
// A 2xx reply that carries an error envelope (a server that answers 200 and
// then sends an error frame) has no status to go by, so it is classified from
// the envelope's code or type, exactly like an in-stream error frame.
func DefaultMapError(resp *http.Response, body []byte) *gwerr.Error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		frame := firstSSEData(body)
		if _, ok := parseEnvelope(frame); ok {
			return streamError(frame)
		}
	}
	env, ok := parseEnvelope(body)
	if !ok {
		return gwerr.FromStatus(resp.StatusCode, resp.Header, "", unparseableMessage)
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, env.effectiveCode(), env.Message)
}

// firstSSEData returns the payload of the first "data:" line when body is
// SSE-framed, and body unchanged otherwise.
func firstSSEData(body []byte) []byte {
	b := bytes.TrimSpace(body)
	rest, ok := bytes.CutPrefix(b, []byte("data:"))
	if !ok {
		return body
	}
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	return bytes.TrimSpace(line)
}

// streamError classifies an error frame that arrived on a 200 stream. Such a
// frame has no HTTP status, so the code or type decides the kind. This is the
// only place the adapter matches strings, at the adapter boundary.
func streamError(frame []byte) *gwerr.Error {
	env, ok := parseEnvelope(frame)
	if !ok {
		// The frame had an "error" key we could not read; keep it opaque.
		return gwerr.New(gwerr.KindUpstream, 0, "", unparseableMessage)
	}
	code := env.effectiveCode()
	if n, err := strconv.Atoi(code); err == nil && n >= 100 && n <= 599 {
		return gwerr.FromStatus(n, nil, code, env.Message)
	}
	kind := kindForStreamCode(env.Code)
	if kind == gwerr.KindUpstream {
		kind = kindForStreamCode(env.Type)
	}
	return gwerr.New(kind, 0, code, env.Message)
}

func kindForStreamCode(code string) gwerr.Kind {
	switch code {
	case "rate_limit_exceeded", "insufficient_quota", "rate_limit_error":
		return gwerr.KindQuota
	case "server_error", "overloaded_error", "timeout", "service_unavailable":
		return gwerr.KindRetryable
	case "invalid_api_key", "authentication_error", "permission_error":
		return gwerr.KindAuth
	case "invalid_request_error", "context_length_exceeded":
		return gwerr.KindBadRequest
	}
	return gwerr.KindUpstream
}
