package sqlstore

import (
	"context"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// ClaimBudgetAlert implements store.BudgetAlerts. It emits no change signal.
func (s *Store) ClaimBudgetAlert(ctx context.Context, a store.BudgetAlert) (bool, error) {
	var n int64
	err := s.write(ctx, "claim budget alert", false, func(q *sqlcgen.Queries) (err error) {
		n, err = q.ClaimBudgetAlert(ctx, sqlcgen.ClaimBudgetAlertParams{
			ScopeType: string(a.ScopeType), ScopeID: a.ScopeID, Period: string(a.Period),
			ResetAt: toMS(a.ResetAt), Threshold: int64(a.Threshold), FiredAt: s.now().UnixMilli(),
		})
		return err
	})
	return n == 1, err
}

// ReleaseBudgetAlert implements store.BudgetAlerts.
func (s *Store) ReleaseBudgetAlert(ctx context.Context, a store.BudgetAlert) error {
	return s.write(ctx, "release budget alert", false, func(q *sqlcgen.Queries) error {
		return q.ReleaseBudgetAlert(ctx, sqlcgen.ReleaseBudgetAlertParams{
			ScopeType: string(a.ScopeType), ScopeID: a.ScopeID, Period: string(a.Period),
			ResetAt: toMS(a.ResetAt), Threshold: int64(a.Threshold),
		})
	})
}
