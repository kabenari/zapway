package anthropic

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// This file exposes the Messages translator to sibling adapters in this module
// (providers/vertex serves Claude through the same body shape). It only wraps
// existing unexported functions; there is no behaviour of its own. These
// functions are not part of the plugin contract in pkg/provider.

// BuildRequest returns the Messages body for req. defaultMaxTokens is used when
// req sets no output limit. It never mutates req.
func BuildRequest(req *canonical.ChatRequest, stream bool, defaultMaxTokens int) ([]byte, error) {
	return buildRequest(req, stream, settings{DefaultMaxTokens: defaultMaxTokens})
}

// DecodeResponse converts a Messages reply into a canonical response.
func DecodeResponse(raw []byte) (*canonical.ChatResponse, error) { return decodeResponse(raw) }

// OpenStream wraps an SSE body, reads the first frame and returns the stream.
// A first-frame failure is returned here and the body is closed. A body that
// ends before its first event is returned as an already-finished stream, as in
// Adapter.ChatStream.
func OpenStream(body io.ReadCloser) (canonical.Stream, error) {
	st := newEventStream(body)
	if err := st.prime(); err != nil {
		if !errors.Is(err, io.EOF) {
			_ = st.Close()
			return nil, err
		}
		st.err = io.EOF
	}
	return st, nil
}

// MapError normalises a non-2xx reply in the Anthropic error shape.
func MapError(resp *http.Response, body []byte) *gwerr.Error { return mapError(resp, body) }

// ParseAnthropicError reports whether body is an Anthropic error object
// ({"type":"error",...}).
func ParseAnthropicError(body []byte) bool {
	_, _, ok := parseError(body)
	return ok
}

// StreamError classifies an error frame that arrived inside a 200 stream.
func StreamError(frame []byte) *gwerr.Error { return streamError(frame) }

// UsageFromMessage parses the usage object of a Messages reply, or of a
// message_start or message_delta event, and folds the cache counters in. It
// returns nil when raw carries no usage.
func UsageFromMessage(raw []byte) *canonical.Usage {
	var p struct {
		Usage   *wireUsage `json:"usage"`
		Message *struct {
			Usage *wireUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	switch {
	case p.Usage != nil:
		return p.Usage.canonical()
	case p.Message != nil && p.Message.Usage != nil:
		return p.Message.Usage.canonical()
	}
	return nil
}
