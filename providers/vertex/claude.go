package vertex

import (
	"encoding/json"
	"io"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/providers/anthropic"
	"github.com/zapway/zapway/providers/gemini"
)

// claudeBody builds the rawPredict body for req: the Anthropic Messages body
// with model removed (the URL carries it) and anthropic_version set. stream
// stays in the body for streamRawPredict. response_format and n > 1 are
// rejected by the shared translator.
func claudeBody(req *canonical.ChatRequest, stream bool) ([]byte, error) {
	b, err := anthropic.BuildRequest(req, stream, defaultMaxTokens)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil || fields == nil {
		return nil, badRequest("", "request body cannot be encoded")
	}
	delete(fields, "model")
	fields["anthropic_version"] = json.RawMessage(`"` + claudeVersion + `"`)
	return json.Marshal(fields)
}

// decodeChat decodes a non-streaming reply of the route's publisher.
func decodeChat(rt route, raw []byte) (*canonical.ChatResponse, error) {
	if rt.publisher == publisherAnthropic {
		return anthropic.DecodeResponse(raw)
	}
	return gemini.DecodeResponse(raw)
}

// openChatStream wraps an open SSE body of the route's publisher. It reads the
// first frame, so a first-frame error is returned here and the body is closed.
func openChatStream(rt route, body io.ReadCloser) (canonical.Stream, error) {
	if rt.publisher == publisherAnthropic {
		return anthropic.OpenStream(body)
	}
	return gemini.OpenStream(body)
}
