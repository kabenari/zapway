package sqlstore

import (
	"context"
	"fmt"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// SaveModelListing implements store.ModelWatch.
func (s *Store) SaveModelListing(ctx context.Context, l store.ModelListing) error {
	if err := required("source", l.Source); err != nil {
		return fmt.Errorf("save model listing: %w", err)
	}
	models := "[]"
	if len(l.Models) > 0 {
		var err error
		if models, err = jsonText("models", l.Models); err != nil {
			return fmt.Errorf("save model listing: %w", err)
		}
	}
	var unsupported int64
	if l.Unsupported {
		unsupported = 1
	}
	return s.write(ctx, "save model listing", false, func(q *sqlcgen.Queries) error {
		return q.SaveModelListing(ctx, sqlcgen.SaveModelListingParams{
			Source: l.Source, Fingerprint: l.Fingerprint, FetchedAt: toMS(l.FetchedAt), AttemptedAt: toMS(l.AttemptedAt),
			Unsupported: unsupported, Error: cleanText(l.Error), Models: cleanText(models),
		})
	})
}

// ListModelListings implements store.ModelWatch.
func (s *Store) ListModelListings(ctx context.Context) ([]store.ModelListing, error) {
	rows, err := s.r.ListModelListings(ctx)
	return many(s.d, "list model listings", rows, err, func(r sqlcgen.ModelListing) store.ModelListing {
		return store.ModelListing{Source: r.Source, Fingerprint: r.Fingerprint, FetchedAt: fromMS(r.FetchedAt),
			AttemptedAt: fromMS(r.AttemptedAt), Unsupported: r.Unsupported != 0, Error: r.Error, Models: jsonRaw(r.Models)}
	})
}

// DeleteModelListing implements store.ModelWatch.
func (s *Store) DeleteModelListing(ctx context.Context, source string) error {
	return s.write(ctx, "delete model listing", false, func(q *sqlcgen.Queries) error {
		return q.DeleteModelListing(ctx, source)
	})
}

// ClaimModelAlert implements store.ModelWatch.
func (s *Store) ClaimModelAlert(ctx context.Context, problem, stage string) (bool, error) {
	var n int64
	err := s.write(ctx, "claim model alert", false, func(q *sqlcgen.Queries) (err error) {
		n, err = q.ClaimModelAlert(ctx, sqlcgen.ClaimModelAlertParams{
			Problem: cleanText(problem), Stage: stage, FiredAt: s.now().UnixMilli(),
		})
		return err
	})
	return n == 1, err
}

// ReleaseModelAlert implements store.ModelWatch.
func (s *Store) ReleaseModelAlert(ctx context.Context, problem, stage string) error {
	return s.write(ctx, "release model alert", false, func(q *sqlcgen.Queries) error {
		return q.ReleaseModelAlert(ctx, sqlcgen.ReleaseModelAlertParams{Problem: cleanText(problem), Stage: stage})
	})
}
