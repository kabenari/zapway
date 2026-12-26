package store

import (
	"context"
	"time"
)

// ScopeShared is the budget scope of a SharedBudget: the scope id is the shared
// budget's id. It carries budgets only, never a policy.
const ScopeShared ScopeType = "shared"

// PrefixSharedBudget starts a shared budget id.
const PrefixSharedBudget = "sbud"

// SharedBudget is a named spend limit that many keys draw from. Its limits and
// spend are Budget rows with ScopeShared.
type SharedBudget struct {
	ID    string
	OrgID string
	Name  string
	// ProviderID limits the budget to calls that provider serves; nil counts
	// every call. It is fixed at creation.
	ProviderID *string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// SharedBudgetAttachment says that a key draws from a shared budget.
type SharedBudgetAttachment struct {
	KeyID    string
	BudgetID string
}

// SharedBudgets manages shared budgets and which keys use them.
type SharedBudgets interface {
	CreateSharedBudget(ctx context.Context, b SharedBudget) (SharedBudget, error)
	GetSharedBudget(ctx context.Context, id string) (SharedBudget, error)
	ListSharedBudgets(ctx context.Context, orgID string) ([]SharedBudget, error)
	RenameSharedBudget(ctx context.Context, id, name string) (SharedBudget, error)
	// DeleteSharedBudget also deletes its budget rows. It fails with
	// ErrReference while a key uses it.
	DeleteSharedBudget(ctx context.Context, id string) error
	// SetKeySharedBudgets replaces the shared budgets a key draws from.
	SetKeySharedBudgets(ctx context.Context, keyID string, budgetIDs []string) error
	// ListSharedBudgetAttachments reads every attachment, for the snapshot
	// builder.
	ListSharedBudgetAttachments(ctx context.Context) ([]SharedBudgetAttachment, error)
}
