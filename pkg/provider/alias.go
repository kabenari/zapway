package provider

import "github.com/zapway/zapway/internal/canonical"

// Aliases of the canonical types in the Provider signatures, so out-of-tree
// plugins can name them. The canonical package itself is internal.
type (
	// ChatRequest is the internal request every adapter accepts.
	ChatRequest = canonical.ChatRequest
	// ChatResponse is the internal non-streaming reply.
	ChatResponse = canonical.ChatResponse
	// Stream is a provider's streaming reply as typed events.
	Stream = canonical.Stream
	// Usage carries the token counters cost and budgets read.
	Usage = canonical.Usage
)
