package sqlstore

import (
	"context"
	"fmt"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func sharedBudgetFrom(r sqlcgen.SharedBudget) store.SharedBudget {
	return store.SharedBudget{
		ID: r.ID, OrgID: r.OrgID, Name: r.Name, ProviderID: strPtr(r.ProviderID),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

func attachmentFrom(r sqlcgen.KeySharedBudget) store.SharedBudgetAttachment {
	return store.SharedBudgetAttachment{KeyID: r.KeyID, BudgetID: r.BudgetID}
}

// CreateSharedBudget implements store.SharedBudgets.
func (s *Store) CreateSharedBudget(ctx context.Context, b store.SharedBudget) (store.SharedBudget, error) {
	if err := required("shared budget name", b.Name); err != nil {
		return store.SharedBudget{}, fmt.Errorf("create shared budget: %w", err)
	}
	now := s.now()
	var row sqlcgen.SharedBudget
	err := s.write(ctx, "create shared budget", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateSharedBudget(ctx, sqlcgen.CreateSharedBudgetParams{
			ID: idOr(b.ID, store.PrefixSharedBudget), OrgID: b.OrgID, Name: b.Name, ProviderID: nullStr(b.ProviderID),
			CreatedAt: tsOr(b.CreatedAt, now), UpdatedAt: tsOr(b.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.SharedBudget{}, err
	}
	return sharedBudgetFrom(row), nil
}

// GetSharedBudget implements store.SharedBudgets.
func (s *Store) GetSharedBudget(ctx context.Context, id string) (store.SharedBudget, error) {
	row, err := s.r.GetSharedBudget(ctx, id)
	return one(s.d, "get shared budget", row, err, sharedBudgetFrom)
}

// ListSharedBudgets implements store.SharedBudgets.
func (s *Store) ListSharedBudgets(ctx context.Context, orgID string) ([]store.SharedBudget, error) {
	rows, err := s.r.ListSharedBudgets(ctx, orgID)
	return many(s.d, "list shared budgets", rows, err, sharedBudgetFrom)
}

// RenameSharedBudget implements store.SharedBudgets.
func (s *Store) RenameSharedBudget(ctx context.Context, id, name string) (store.SharedBudget, error) {
	if err := required("shared budget name", name); err != nil {
		return store.SharedBudget{}, fmt.Errorf("rename shared budget: %w", err)
	}
	var row sqlcgen.SharedBudget
	err := s.write(ctx, "rename shared budget", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.RenameSharedBudget(ctx, sqlcgen.RenameSharedBudgetParams{Name: name, UpdatedAt: s.now().UnixMilli(), ID: id})
		return err
	})
	if err != nil {
		return store.SharedBudget{}, err
	}
	return sharedBudgetFrom(row), nil
}

// DeleteSharedBudget implements store.SharedBudgets. The attachment foreign key
// refuses the delete while a key uses the budget.
func (s *Store) DeleteSharedBudget(ctx context.Context, id string) error {
	return s.deleteScoped(ctx, "delete shared budget", store.ScopeShared, id, func(q *sqlcgen.Queries) (int64, error) {
		return q.DeleteSharedBudget(ctx, id)
	})
}

// SetKeySharedBudgets implements store.SharedBudgets.
func (s *Store) SetKeySharedBudgets(ctx context.Context, keyID string, budgetIDs []string) error {
	return s.write(ctx, "set key shared budgets", true, func(q *sqlcgen.Queries) error {
		if err := q.DetachSharedBudgets(ctx, keyID); err != nil {
			return err
		}
		for _, id := range budgetIDs {
			if err := q.AttachSharedBudget(ctx, sqlcgen.AttachSharedBudgetParams{KeyID: keyID, BudgetID: id}); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListSharedBudgetAttachments implements store.SharedBudgets.
func (s *Store) ListSharedBudgetAttachments(ctx context.Context) ([]store.SharedBudgetAttachment, error) {
	rows, err := s.r.ListSharedBudgetAttachments(ctx)
	return many(s.d, "list shared budget attachments", rows, err, attachmentFrom)
}
