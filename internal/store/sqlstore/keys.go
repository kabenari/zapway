package sqlstore

import (
	"context"
	"fmt"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func validateKey(k store.VirtualKey) (metadata string, err error) {
	if err := required("key hash", k.KeyHash); err != nil {
		return "", err
	}
	if err := required("key prefix", k.KeyPrefix); err != nil {
		return "", err
	}
	return jsonText("key metadata", k.Metadata)
}

// CreateVirtualKey implements store.Keys. The store keeps the hash and prefix
// it is given and never sees the key itself.
func (s *Store) CreateVirtualKey(ctx context.Context, k store.VirtualKey) (store.VirtualKey, error) {
	metadata, err := validateKey(k)
	if err != nil {
		return store.VirtualKey{}, fmt.Errorf("create virtual key: %w", err)
	}
	now := s.now()
	var row sqlcgen.VirtualKey
	err = s.write(ctx, "create virtual key", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateVirtualKey(ctx, sqlcgen.CreateVirtualKeyParams{
			ID: idOr(k.ID, store.PrefixKey), OrgID: k.OrgID, Name: k.Name, KeyHash: k.KeyHash, KeyPrefix: k.KeyPrefix,
			UserID: nullStr(k.UserID), TeamID: nullStr(k.TeamID), ConfigID: nullStr(k.ConfigID),
			Metadata: metadata, Disabled: k.Disabled, ExpiresAt: toMS(k.ExpiresAt),
			CreatedAt: tsOr(k.CreatedAt, now), UpdatedAt: tsOr(k.UpdatedAt, now),
			ServiceAccountID: nullStr(k.ServiceAccountID), PolicyID: nullStr(k.PolicyID),
		})
		return err
	})
	if err != nil {
		return store.VirtualKey{}, err
	}
	return keyFrom(row), nil
}

// GetVirtualKey implements store.Keys.
func (s *Store) GetVirtualKey(ctx context.Context, id string) (store.VirtualKey, error) {
	row, err := s.r.GetVirtualKey(ctx, id)
	return one(s.d, "get virtual key", row, err, keyFrom)
}

// GetVirtualKeyByHash implements store.Keys. It matches the exact hash only.
func (s *Store) GetVirtualKeyByHash(ctx context.Context, hash string) (store.VirtualKey, error) {
	row, err := s.r.GetVirtualKeyByHash(ctx, hash)
	return one(s.d, "get virtual key by hash", row, err, keyFrom)
}

// ListVirtualKeys implements store.Keys.
func (s *Store) ListVirtualKeys(ctx context.Context, orgID string) ([]store.VirtualKey, error) {
	rows, err := s.r.ListVirtualKeys(ctx, orgID)
	return many(s.d, "list virtual keys", rows, err, keyFrom)
}

// UpdateVirtualKey implements store.Keys.
func (s *Store) UpdateVirtualKey(ctx context.Context, k store.VirtualKey) (store.VirtualKey, error) {
	metadata, err := validateKey(k)
	if err != nil {
		return store.VirtualKey{}, fmt.Errorf("update virtual key: %w", err)
	}
	var row sqlcgen.VirtualKey
	err = s.write(ctx, "update virtual key", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateVirtualKey(ctx, sqlcgen.UpdateVirtualKeyParams{
			Name: k.Name, KeyHash: k.KeyHash, KeyPrefix: k.KeyPrefix,
			UserID: nullStr(k.UserID), TeamID: nullStr(k.TeamID), ConfigID: nullStr(k.ConfigID),
			Metadata: metadata, Disabled: k.Disabled, ExpiresAt: toMS(k.ExpiresAt),
			UpdatedAt: s.now().UnixMilli(), ID: k.ID, PolicyID: nullStr(k.PolicyID),
		})
		return err
	})
	if err != nil {
		return store.VirtualKey{}, err
	}
	return keyFrom(row), nil
}

// DeleteVirtualKey implements store.Keys. The key's policy and budget rows go
// in the same transaction.
func (s *Store) DeleteVirtualKey(ctx context.Context, id string) error {
	return s.deleteScoped(ctx, "delete virtual key", store.ScopeKey, id, func(q *sqlcgen.Queries) (int64, error) {
		if err := q.DeleteRecentRequestsOfKey(ctx, id); err != nil {
			return 0, err
		}
		return q.DeleteVirtualKey(ctx, id)
	})
}
