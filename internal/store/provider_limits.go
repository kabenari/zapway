package store

import (
	"context"
	"time"
)

// ProviderLimit is the limits of one provider, or of one of its API keys, and
// the spend counted against its budget. A limit of 0 is no limit.
type ProviderLimit struct {
	// ScopeID is the credential's id for a key, else the provider's.
	ScopeID    string
	ProviderID string
	// CredentialID is "" for a whole provider.
	CredentialID string

	RPM, TPM      int64
	BudgetNanoUSD int64
	// Period is the budget's, and "" without a budget.
	Period Period

	// BudgetEpoch changes when a budget is added or its period changes; spend
	// restarts then. The store sets it, SpentNanoUSD and ResetAt.
	BudgetEpoch  int64
	SpentNanoUSD int64
	ResetAt      time.Time

	CreatedAt time.Time
	UpdatedAt time.Time
}

// ProviderSpend is the live spend of one provider budget, as written by the
// admission flusher.
type ProviderSpend struct {
	ScopeID      string
	Epoch        int64
	SpentNanoUSD int64
	ResetAt      time.Time // zero = none
}

// ProviderLimits manages the limits of providers and their credentials. Rows
// go with their provider or credential.
type ProviderLimits interface {
	// SetProviderLimit creates or replaces the limits of l's scope. With no
	// limit set it deletes them and returns the zero value.
	SetProviderLimit(ctx context.Context, l ProviderLimit) (ProviderLimit, error)
	// ListProviderLimits reads every row, for the snapshot builder.
	ListProviderLimits(ctx context.Context) ([]ProviderLimit, error)
	// SaveProviderSpend writes absolute spend. A row whose budget epoch has
	// changed is left alone. It emits no change signal.
	SaveProviderSpend(ctx context.Context, rows []ProviderSpend) error
}
