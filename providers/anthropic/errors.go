package anthropic

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/zapway/zapway/pkg/gwerr"
)

// unparseableMessage replaces the message when an error body cannot be read.
// The raw body is never copied into an error, because providers can echo
// prompt text.
const unparseableMessage = "unparseable upstream error body"

type wireError struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// parseError reads {"type":"error","error":{"type","message"}}. request_id is dropped.
func parseError(body []byte) (typ, msg string, ok bool) {
	var e wireError
	if err := json.Unmarshal(body, &e); err != nil || e.Type != "error" {
		return "", "", false
	}
	return e.Error.Type, e.Error.Message, true
}

// mapError normalises a non-2xx reply. The status decides the kind (see
// gwerr.FromStatus); the body supplies the code and message.
//
// A 2xx reply whose body is an SSE error frame (the first frame of a stream)
// has no status to go by, so it is classified like an in-stream error frame.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if frame := firstSSEData(body); frame != nil {
			return streamError(frame)
		}
	}
	typ, msg, ok := parseError(body)
	if !ok {
		return gwerr.FromStatus(resp.StatusCode, resp.Header, "", unparseableMessage)
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, typ, msg)
}

// firstSSEData returns the payload of the first "data:" line of an SSE body, or
// nil when body has none.
func firstSSEData(body []byte) []byte {
	for _, line := range bytes.Split(body, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
			return bytes.TrimSpace(rest)
		}
	}
	return nil
}

// streamError classifies an error frame that arrived on a 200 stream. Such a
// frame has no HTTP status, so error.type decides the kind.
func streamError(frame []byte) *gwerr.Error {
	typ, msg, ok := parseError(frame)
	if !ok {
		return gwerr.New(gwerr.KindUpstream, 0, "", unparseableMessage)
	}
	return gwerr.New(kindForType(typ), 0, typ, msg)
}

func kindForType(t string) gwerr.Kind {
	switch t {
	case "overloaded_error", "api_error", "timeout_error":
		return gwerr.KindRetryable
	case "rate_limit_error":
		return gwerr.KindQuota
	case "authentication_error", "permission_error":
		return gwerr.KindAuth
	case "invalid_request_error", "not_found_error", "request_too_large":
		return gwerr.KindBadRequest
	}
	return gwerr.KindUpstream
}
