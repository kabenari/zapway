package sqlstore

import (
	"context"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func commitmentFrom(r sqlcgen.ProviderCommitment) store.ProviderCommitment {
	return store.ProviderCommitment{
		ProviderID: r.ProviderID, Kind: store.CommitmentKind(r.Kind), AmountNanoUSD: r.AmountNanousd,
		UsedBeforeNanoUSD: r.UsedBeforeNanousd, StartsAt: fromMS(r.StartsAt), EndsAt: fromMS(r.EndsAt),
		CreatedAt: fromMS(r.CreatedAt), UpdatedAt: fromMS(r.UpdatedAt),
	}
}

// SetProviderCommitment implements store.ProviderCommitments.
func (s *Store) SetProviderCommitment(ctx context.Context, c store.ProviderCommitment) (store.ProviderCommitment, error) {
	const op = "set provider commitment"
	switch {
	case c.Kind != store.CommitmentPromised && c.Kind != store.CommitmentCredit:
		return store.ProviderCommitment{}, fmt.Errorf("%s: %w: invalid kind %q", op, store.ErrInvalid, c.Kind)
	case c.AmountNanoUSD <= 0 || c.UsedBeforeNanoUSD < 0:
		return store.ProviderCommitment{}, fmt.Errorf("%s: %w: invalid amount", op, store.ErrInvalid)
	case c.StartsAt.IsZero() || !c.EndsAt.After(c.StartsAt):
		return store.ProviderCommitment{}, fmt.Errorf("%s: %w: the end must be after the start", op, store.ErrInvalid)
	}
	now := s.now().UnixMilli()
	var row sqlcgen.ProviderCommitment
	err := s.write(ctx, op, false, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpsertProviderCommitment(ctx, sqlcgen.UpsertProviderCommitmentParams{
			ProviderID: c.ProviderID, Kind: string(c.Kind), AmountNanousd: c.AmountNanoUSD,
			UsedBeforeNanousd: c.UsedBeforeNanoUSD, StartsAt: c.StartsAt.UnixMilli(), EndsAt: c.EndsAt.UnixMilli(),
			CreatedAt: now, UpdatedAt: now,
		})
		return err
	})
	if err != nil {
		return store.ProviderCommitment{}, err
	}
	return commitmentFrom(row), nil
}

// GetProviderCommitment implements store.ProviderCommitments.
func (s *Store) GetProviderCommitment(ctx context.Context, providerID string) (store.ProviderCommitment, error) {
	row, err := s.r.GetProviderCommitment(ctx, providerID)
	if err != nil {
		return store.ProviderCommitment{}, s.d.mapErr("get provider commitment", err)
	}
	return commitmentFrom(row), nil
}

// ListProviderCommitments implements store.ProviderCommitments.
func (s *Store) ListProviderCommitments(ctx context.Context) ([]store.ProviderCommitment, error) {
	rows, err := s.r.ListProviderCommitments(ctx)
	return many(s.d, "list provider commitments", rows, err, commitmentFrom)
}

// DeleteProviderCommitment implements store.ProviderCommitments.
func (s *Store) DeleteProviderCommitment(ctx context.Context, providerID string) error {
	var n int64
	err := s.write(ctx, "delete provider commitment", false, func(q *sqlcgen.Queries) (err error) {
		n, err = q.DeleteProviderCommitment(ctx, providerID)
		return err
	})
	if err == nil && n == 0 {
		err = fmt.Errorf("delete provider commitment: %w", store.ErrNotFound)
	}
	return err
}

// ListProviderCosts implements store.Usage.
func (s *Store) ListProviderCosts(ctx context.Context, provider string, from, to time.Time) ([]store.ProviderCost, error) {
	rows, err := s.r.ListProviderCosts(ctx, sqlcgen.ListProviderCostsParams{Provider: provider, FromTs: from.Unix(), ToTs: to.Unix()})
	return many(s.d, "list provider costs", rows, err, func(r sqlcgen.ListProviderCostsRow) store.ProviderCost {
		return store.ProviderCost{KeyID: r.KeyID, Day: time.Unix(r.Day, 0).UTC(), CostNanoUSD: r.CostNanousd}
	})
}
