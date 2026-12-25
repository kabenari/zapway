package gemini

import (
	"encoding/json"
	"net/http"

	"github.com/zapway/zapway/pkg/gwerr"
)

// unparseableMessage replaces the message when an error body cannot be read.
// The raw body is never copied into an error, because providers can echo
// prompt text.
const unparseableMessage = "unparseable upstream error body"

type wireError struct {
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// parseError reads {"error":{"code","message","status"}}.
func parseError(body []byte) (status, msg string, ok bool) {
	var e wireError
	if err := json.Unmarshal(body, &e); err != nil || e.Error == nil {
		return "", "", false
	}
	return e.Error.Status, e.Error.Message, true
}

// mapError normalises a non-2xx reply. The HTTP status decides the kind (see
// gwerr.FromStatus); the body supplies the code (the gRPC-style status) and the
// message. The request URL is never part of the error.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	st, msg, ok := parseError(body)
	if !ok {
		return gwerr.FromStatus(resp.StatusCode, resp.Header, "", unparseableMessage)
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, st, msg)
}

// streamError classifies an error object that arrived inside a 200 stream. It
// has no HTTP status, so the gRPC-style status decides the kind.
func streamError(frame []byte) *gwerr.Error {
	st, msg, ok := parseError(frame)
	if !ok {
		return gwerr.New(gwerr.KindUpstream, 0, "", unparseableMessage)
	}
	return gwerr.New(kindForStatus(st), 0, st, msg)
}

func kindForStatus(s string) gwerr.Kind {
	switch s {
	case "RESOURCE_EXHAUSTED":
		return gwerr.KindQuota
	case "UNAUTHENTICATED", "PERMISSION_DENIED":
		return gwerr.KindAuth
	case "INVALID_ARGUMENT", "NOT_FOUND", "FAILED_PRECONDITION":
		return gwerr.KindBadRequest
	case "UNAVAILABLE", "DEADLINE_EXCEEDED", "INTERNAL", "ABORTED":
		return gwerr.KindRetryable
	}
	return gwerr.KindUpstream
}
