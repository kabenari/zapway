package sqlstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func providerLimitFrom(r sqlcgen.ProviderLimit) store.ProviderLimit {
	return store.ProviderLimit{
		ScopeID: r.ScopeID, ProviderID: r.ProviderID, CredentialID: r.CredentialID.String,
		RPM: r.Rpm, TPM: r.Tpm, BudgetNanoUSD: r.BudgetNanousd, Period: store.Period(r.BudgetPeriod),
		BudgetEpoch: r.BudgetEpoch, SpentNanoUSD: r.SpentNanousd, ResetAt: fromMS(r.ResetAt),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

// SetProviderLimit implements store.ProviderLimits.
func (s *Store) SetProviderLimit(ctx context.Context, l store.ProviderLimit) (store.ProviderLimit, error) {
	const op = "set provider limit"
	scope := cmp.Or(l.CredentialID, l.ProviderID)
	switch {
	case l.ProviderID == "":
		return store.ProviderLimit{}, fmt.Errorf("%s: %w: provider_id is required", op, store.ErrInvalid)
	case l.RPM < 0 || l.TPM < 0 || l.BudgetNanoUSD < 0:
		return store.ProviderLimit{}, fmt.Errorf("%s: %w: a limit must not be negative", op, store.ErrInvalid)
	case l.BudgetNanoUSD > 0 && !l.Period.Valid():
		return store.ProviderLimit{}, fmt.Errorf("%s: %w: invalid period %q", op, store.ErrInvalid, l.Period)
	}
	if l.BudgetNanoUSD == 0 {
		l.Period = ""
	}
	empty := l.RPM == 0 && l.TPM == 0 && l.BudgetNanoUSD == 0
	now := s.now()
	var row sqlcgen.ProviderLimit
	err := s.write(ctx, op, true, func(q *sqlcgen.Queries) error {
		if empty {
			return q.DeleteProviderLimit(ctx, scope)
		}
		next := sqlcgen.UpsertProviderLimitParams{
			ScopeID: scope, ProviderID: l.ProviderID,
			CredentialID: sql.NullString{String: l.CredentialID, Valid: l.CredentialID != ""},
			Rpm:          l.RPM, Tpm: l.TPM, BudgetNanousd: l.BudgetNanoUSD, BudgetPeriod: string(l.Period),
			CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		}
		cur, err := q.GetProviderLimit(ctx, scope)
		switch {
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		case err == nil && l.BudgetNanoUSD > 0 && cur.BudgetPeriod == string(l.Period):
			// The same budget with another amount keeps its spend.
			next.BudgetEpoch, next.SpentNanousd, next.ResetAt = cur.BudgetEpoch, cur.SpentNanousd, cur.ResetAt
		case l.BudgetNanoUSD > 0:
			next.BudgetEpoch = max(now.UnixMilli(), cur.BudgetEpoch+1)
		default:
			next.BudgetEpoch = cur.BudgetEpoch
		}
		row, err = q.UpsertProviderLimit(ctx, next)
		return err
	})
	if err != nil || empty {
		return store.ProviderLimit{}, err
	}
	return providerLimitFrom(row), nil
}

// ListProviderLimits implements store.ProviderLimits.
func (s *Store) ListProviderLimits(ctx context.Context) ([]store.ProviderLimit, error) {
	rows, err := s.r.ListProviderLimits(ctx)
	return many(s.d, "list provider limits", rows, err, providerLimitFrom)
}

// SaveProviderSpend implements store.ProviderLimits.
func (s *Store) SaveProviderSpend(ctx context.Context, rows []store.ProviderSpend) error {
	if len(rows) == 0 {
		return nil
	}
	for _, r := range rows {
		if r.SpentNanoUSD < 0 {
			return fmt.Errorf("save provider spend: %w: spent must not be negative", store.ErrInvalid)
		}
	}
	// A fixed order keeps concurrent flushes from deadlocking on row locks.
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b store.ProviderSpend) int { return cmp.Compare(a.ScopeID, b.ScopeID) })
	return s.write(ctx, "save provider spend", false, func(q *sqlcgen.Queries) error {
		for _, r := range sorted {
			if err := q.UpdateProviderSpend(ctx, sqlcgen.UpdateProviderSpendParams{
				SpentNanousd: r.SpentNanoUSD, ResetAt: toMS(r.ResetAt), ScopeID: r.ScopeID, BudgetEpoch: r.Epoch,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
