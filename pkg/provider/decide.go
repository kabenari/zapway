package provider

import (
	"context"

	"github.com/zapway/zapway/internal/canonical"
)

// Aliases of the canonical decision types.
type (
	DecisionRequest  = canonical.DecisionRequest
	DecisionResponse = canonical.DecisionResponse
)

// Decider is implemented by providers of decision models, declared by the
// manifest capability "decisions".
type Decider interface {
	// Decide answers every question of req, in order. A question or input the
	// provider cannot take is a gwerr.KindBadRequest error, never dropped. It
	// must not mutate req.
	Decide(ctx context.Context, req *canonical.DecisionRequest) (*canonical.DecisionResponse, error)
}
