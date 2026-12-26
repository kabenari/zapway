package sqlstore

import (
	"context"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// SaveResponseAffinities implements store.ResponseAffinities. It emits no
// change signal.
func (s *Store) SaveResponseAffinities(ctx context.Context, put []store.ResponseAffinity, del []store.ResponseRef) error {
	return s.write(ctx, "save response affinities", false, func(q *sqlcgen.Queries) error {
		for _, d := range del {
			if err := q.DeleteResponseAffinity(ctx, sqlcgen.DeleteResponseAffinityParams{KeyID: d.KeyID, ResponseID: d.ResponseID}); err != nil {
				return err
			}
		}
		for _, a := range put {
			if err := q.UpsertResponseAffinity(ctx, sqlcgen.UpsertResponseAffinityParams{
				KeyID: a.KeyID, ResponseID: a.ResponseID, OrgID: a.OrgID, ProviderID: a.ProviderID,
				CredentialID: a.CredentialID, Slug: a.Slug, Tokens: a.Tokens, ExpiresAt: toMS(a.ExpiresAt),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListResponseAffinities implements store.ResponseAffinities.
func (s *Store) ListResponseAffinities(ctx context.Context, now time.Time, limit int) ([]store.ResponseAffinity, error) {
	rows, err := s.r.ListResponseAffinities(ctx, sqlcgen.ListResponseAffinitiesParams{ExpiresAt: toMS(now), Limit: int64(limit)})
	if err != nil {
		return nil, s.d.mapErr("list response affinities", err)
	}
	out := make([]store.ResponseAffinity, len(rows))
	for i, r := range rows {
		out[i] = store.ResponseAffinity{
			ResponseRef: store.ResponseRef{KeyID: r.KeyID, ResponseID: r.ResponseID},
			OrgID:       r.OrgID, ProviderID: r.ProviderID, CredentialID: r.CredentialID,
			Slug: r.Slug, Tokens: r.Tokens, ExpiresAt: fromMS(r.ExpiresAt),
		}
	}
	return out, nil
}

// PruneResponseAffinities implements store.ResponseAffinities.
func (s *Store) PruneResponseAffinities(ctx context.Context, now time.Time) error {
	return s.write(ctx, "prune response affinities", false, func(q *sqlcgen.Queries) error {
		return q.PruneResponseAffinities(ctx, toMS(now))
	})
}
