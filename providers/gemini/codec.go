package gemini

import (
	"io"
	"net/http"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// This file exposes the generateContent translator to sibling adapters in this
// module (providers/vertex serves the same wire format). It only wraps existing
// unexported functions; there is no behaviour of its own. These functions are
// not part of the plugin contract in pkg/provider.

// BuildRequest returns the generateContent JSON body for req. It never mutates req.
func BuildRequest(req *canonical.ChatRequest) ([]byte, error) { return buildRequest(req) }

// DecodeResponse converts a generateContent reply into a canonical response.
func DecodeResponse(raw []byte) (*canonical.ChatResponse, error) { return decodeResponse(raw) }

// OpenStream wraps an SSE body, reads the first frame and returns the stream.
// A first-frame failure is returned here and the body is closed.
func OpenStream(body io.ReadCloser) (canonical.Stream, error) {
	st := newEventStream(body)
	if err := st.prime(); err != nil {
		_ = st.Close()
		return nil, err
	}
	return st, nil
}

// MapError normalises a non-2xx Google-shaped reply.
func MapError(resp *http.Response, body []byte) *gwerr.Error { return mapError(resp, body) }

// ParseGoogleError reports whether body is a Google error object
// ({"error":{...}}).
func ParseGoogleError(body []byte) bool {
	_, _, ok := parseError(body)
	return ok
}
