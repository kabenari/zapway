package store

import (
	"context"
	"time"
)

// CommitmentKind says what a ProviderCommitment is.
type CommitmentKind string

// CommitmentKind values.
const (
	// CommitmentPromised is spend promised to the provider.
	CommitmentPromised CommitmentKind = "commitment"
	// CommitmentCredit is money paid in advance.
	CommitmentCredit CommitmentKind = "credit"
)

// ProviderCommitment is the one commitment or credit of a provider (WI-86).
type ProviderCommitment struct {
	ProviderID    string
	Kind          CommitmentKind
	AmountNanoUSD int64
	// UsedBeforeNanoUSD was used before StartsAt or outside the gateway.
	UsedBeforeNanoUSD int64
	StartsAt, EndsAt  time.Time

	CreatedAt, UpdatedAt time.Time
}

// ProviderCommitments manages commitments. Rows go with their provider. Writes
// emit no change signal: a background worker reads them.
type ProviderCommitments interface {
	// SetProviderCommitment creates or replaces the provider's commitment.
	SetProviderCommitment(ctx context.Context, c ProviderCommitment) (ProviderCommitment, error)
	// GetProviderCommitment returns ErrNotFound when the provider has none.
	GetProviderCommitment(ctx context.Context, providerID string) (ProviderCommitment, error)
	ListProviderCommitments(ctx context.Context) ([]ProviderCommitment, error)
	// DeleteProviderCommitment returns ErrNotFound when the provider has none.
	DeleteProviderCommitment(ctx context.Context, providerID string) error
}

// ProviderCost is what one key's calls to a provider cost on one UTC day.
type ProviderCost struct {
	KeyID       string
	Day         time.Time // 00:00 UTC
	CostNanoUSD int64
}
