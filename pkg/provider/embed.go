package provider

import (
	"context"

	"github.com/zapway/zapway/internal/canonical"
)

// Embedder is implemented by providers that serve embeddings. It is detected by
// type assertion and declared by the manifest capability "embeddings".
type Embedder interface {
	// Embed sends one embeddings request. Errors are *gwerr.Error (or wrap
	// one); success returns a nil error interface. It must not mutate req: the
	// router shares req across fallback attempts. req.Model is the upstream
	// model or deployment id (the caller copies the request and rewrites it, as
	// for chat).
	Embed(ctx context.Context, req *canonical.EmbeddingRequest) (*canonical.EmbeddingResponse, error)
}
