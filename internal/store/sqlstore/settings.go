package sqlstore

import (
	"context"
	"fmt"

	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// GetSetting implements store.Settings.
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	v, err := s.r.GetSetting(ctx, key)
	if err != nil {
		return "", s.d.mapErr("get setting", err)
	}
	return v, nil
}

// SetSetting implements store.Settings. It emits no change signal.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	if err := required("setting key", key); err != nil {
		return fmt.Errorf("set setting: %w", err)
	}
	return s.write(ctx, "set setting", false, func(q *sqlcgen.Queries) error {
		return q.SetSetting(ctx, sqlcgen.SetSettingParams{Key: key, Value: value, UpdatedAt: s.now().UnixMilli()})
	})
}

// ListSettings implements store.Settings.
func (s *Store) ListSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.r.ListSettings(ctx)
	if err != nil {
		return nil, s.d.mapErr("list settings", err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	return out, nil
}
