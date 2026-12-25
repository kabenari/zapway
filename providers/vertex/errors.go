package vertex

import (
	"net/http"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/providers/anthropic"
	"github.com/zapway/zapway/providers/gemini"
)

// unparseableMessage replaces the message when an error body cannot be read.
// The raw body is never copied into an error, because providers can echo
// prompt text. The request URL, which carries the project id, is never part of
// an error either.
const unparseableMessage = "unparseable upstream error body"

// mapError normalises a non-2xx reply. Vertex answers with the Google error
// shape for both publishers, and Claude can also answer with the Anthropic
// shape, so both are tried. The HTTP status decides the kind in either case.
//
// A 2xx reply whose body is an SSE error frame (a Claude stream whose first
// frame is an error) has no status to go by, so it goes to the Anthropic
// mapper, which classifies it by error.type like an in-stream error frame.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	if resp.StatusCode/100 == 2 {
		return anthropic.MapError(resp, body)
	}
	switch {
	case gemini.ParseGoogleError(body):
		return gemini.MapError(resp, body)
	case anthropic.ParseAnthropicError(body):
		return anthropic.MapError(resp, body)
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, "", unparseableMessage)
}
