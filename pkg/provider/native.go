package provider

import (
	"context"
	"io"
	"net/http"

	"github.com/zapway/zapway/internal/canonical"
)

// NativeRequest is a client body forwarded without translation (D1). The
// adapter rewrites only the model, auth and headers; it never parses the body
// beyond that.
type NativeRequest struct {
	Body   []byte      // raw client body
	Model  string      // upstream model or deployment id to put in the body
	Header http.Header // client headers; the adapter forwards only the ones its provider allows
}

// NativeResponse is a non-streaming passthrough reply.
type NativeResponse struct {
	Status int
	Header http.Header
	Body   []byte
	Usage  *canonical.Usage // parsed from the body; nil when absent
}

// NativeStream is a raw passthrough stream. The adapter parses events only to
// find usage.
type NativeStream interface {
	// ReadCloser yields the upstream bytes, unmodified apart from the model rewrite.
	io.ReadCloser
	// Usage returns the usage seen so far, nil when unknown. It is final after
	// Read returns io.EOF or an error.
	Usage() *canonical.Usage
}

// MessagesNative is implemented by providers that speak /v1/messages natively.
// It is detected by type assertion.
type MessagesNative interface {
	Messages(ctx context.Context, req *NativeRequest) (*NativeResponse, error)
	MessagesStream(ctx context.Context, req *NativeRequest) (NativeStream, error)
}

// MessagesTokenCounter is implemented by native Messages providers that can
// count a request's input tokens. Body is a count_tokens body; a failure must
// not mark the credential unusable for inference.
type MessagesTokenCounter interface {
	CountMessagesTokens(ctx context.Context, req *NativeRequest) (int, error)
}

// ResponsesNative is implemented by providers that speak /v1/responses
// natively. It is detected by type assertion.
type ResponsesNative interface {
	Responses(ctx context.Context, req *NativeRequest) (*NativeResponse, error)
	ResponsesStream(ctx context.Context, req *NativeRequest) (NativeStream, error)
}

// NativeModelFilter is implemented by a native provider that serves only some
// of its upstream models natively, for example Vertex, where Claude takes a
// Messages body and Gemini does not. Without it every model is native.
type NativeModelFilter interface {
	SupportsNativeModel(upstreamModel string) bool
}
