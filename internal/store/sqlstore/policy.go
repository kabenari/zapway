package sqlstore

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func validateScope(scope store.ScopeType, id string) error {
	if !scope.Valid() {
		return fmt.Errorf("%w: invalid scope_type %q", store.ErrInvalid, scope)
	}
	return required("scope_id", id)
}

// UpsertPolicy implements store.Policies. The body is replaced in place and
// the row keeps its ID. The body is opaque to the store beyond being JSON.
func (s *Store) UpsertPolicy(ctx context.Context, scope store.ScopeType, scopeID string, body json.RawMessage) (store.Policy, error) {
	if err := validateScope(scope, scopeID); err != nil {
		return store.Policy{}, fmt.Errorf("upsert policy: %w", err)
	}
	text, err := jsonText("policy body", body)
	if err != nil {
		return store.Policy{}, fmt.Errorf("upsert policy: %w", err)
	}
	now := s.now().UnixMilli()
	var row sqlcgen.Policy
	err = s.write(ctx, "upsert policy", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpsertPolicy(ctx, sqlcgen.UpsertPolicyParams{
			ID: store.NewID(store.PrefixPolicy), ScopeType: string(scope), ScopeID: scopeID, Body: text,
			CreatedAt: now, UpdatedAt: now,
		})
		return err
	})
	if err != nil {
		return store.Policy{}, err
	}
	return policyFrom(row), nil
}

// GetPolicy implements store.Policies.
func (s *Store) GetPolicy(ctx context.Context, scope store.ScopeType, scopeID string) (store.Policy, error) {
	row, err := s.r.GetPolicy(ctx, sqlcgen.GetPolicyParams{ScopeType: string(scope), ScopeID: scopeID})
	return one(s.d, "get policy", row, err, policyFrom)
}

// ListPolicies implements store.Policies.
func (s *Store) ListPolicies(ctx context.Context) ([]store.Policy, error) {
	rows, err := s.r.ListPolicies(ctx)
	return many(s.d, "list policies", rows, err, policyFrom)
}

// DeletePolicy implements store.Policies.
func (s *Store) DeletePolicy(ctx context.Context, scope store.ScopeType, scopeID string) error {
	return s.del(ctx, "delete policy", func(q *sqlcgen.Queries) (int64, error) {
		return q.DeletePolicy(ctx, sqlcgen.DeletePolicyParams{ScopeType: string(scope), ScopeID: scopeID})
	})
}

// UpsertBudget implements store.Budgets. On conflict only the limit changes:
// spent and reset time belong to the budget logic (WI-15).
func (s *Store) UpsertBudget(ctx context.Context, b store.Budget) (store.Budget, error) {
	if err := validateScope(b.ScopeType, b.ScopeID); err != nil {
		return store.Budget{}, fmt.Errorf("upsert budget: %w", err)
	}
	if !b.Period.Valid() {
		return store.Budget{}, fmt.Errorf("upsert budget: %w: invalid period %q", store.ErrInvalid, b.Period)
	}
	if b.LimitNanoUSD < 0 || b.SpentNanoUSD < 0 {
		return store.Budget{}, fmt.Errorf("upsert budget: %w: limit and spent must not be negative", store.ErrInvalid)
	}
	now := s.now()
	var row sqlcgen.Budget
	err := s.write(ctx, "upsert budget", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpsertBudget(ctx, sqlcgen.UpsertBudgetParams{
			ID: idOr(b.ID, store.PrefixBudget), ScopeType: string(b.ScopeType), ScopeID: b.ScopeID, Period: string(b.Period),
			LimitNanousd: b.LimitNanoUSD, SpentNanousd: b.SpentNanoUSD, ResetAt: toMS(b.ResetAt),
			CreatedAt: tsOr(b.CreatedAt, now), UpdatedAt: now.UnixMilli(),
		})
		return err
	})
	if err != nil {
		return store.Budget{}, err
	}
	return budgetFrom(row), nil
}

// GetBudget implements store.Budgets.
func (s *Store) GetBudget(ctx context.Context, scope store.ScopeType, scopeID string, period store.Period) (store.Budget, error) {
	row, err := s.r.GetBudget(ctx, sqlcgen.GetBudgetParams{ScopeType: string(scope), ScopeID: scopeID, Period: string(period)})
	return one(s.d, "get budget", row, err, budgetFrom)
}

// ListBudgets implements store.Budgets.
func (s *Store) ListBudgets(ctx context.Context) ([]store.Budget, error) {
	rows, err := s.r.ListBudgets(ctx)
	return many(s.d, "list budgets", rows, err, budgetFrom)
}

// SaveBudgetSpend implements store.Budgets. It writes absolute spent and reset
// values and deliberately emits no change signal: a flush must not trigger a
// snapshot rebuild.
func (s *Store) SaveBudgetSpend(ctx context.Context, rows []store.BudgetSpend) error {
	if len(rows) == 0 {
		return nil
	}
	for _, r := range rows {
		if r.SpentNanoUSD < 0 {
			return fmt.Errorf("save budget spend: %w: spent must not be negative", store.ErrInvalid)
		}
	}
	// A fixed order keeps concurrent flushes from deadlocking on row locks.
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b store.BudgetSpend) int {
		return cmp.Or(cmp.Compare(a.ScopeType, b.ScopeType), cmp.Compare(a.ScopeID, b.ScopeID), cmp.Compare(a.Period, b.Period))
	})
	return s.write(ctx, "save budget spend", false, func(q *sqlcgen.Queries) error {
		for _, r := range sorted {
			if _, err := q.UpdateBudgetSpend(ctx, sqlcgen.UpdateBudgetSpendParams{
				SpentNanousd: r.SpentNanoUSD, ResetAt: toMS(r.ResetAt),
				ScopeType: string(r.ScopeType), ScopeID: r.ScopeID, Period: string(r.Period),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteBudget implements store.Budgets.
func (s *Store) DeleteBudget(ctx context.Context, scope store.ScopeType, scopeID string, period store.Period) error {
	return s.del(ctx, "delete budget", func(q *sqlcgen.Queries) (int64, error) {
		return q.DeleteBudget(ctx, sqlcgen.DeleteBudgetParams{ScopeType: string(scope), ScopeID: scopeID, Period: string(period)})
	})
}
