package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// ListKeyProtections implements store.Protection.
func (s *Store) ListKeyProtections(ctx context.Context) ([]store.KeyProtection, error) {
	rows, err := s.r.ListKeyProtections(ctx)
	if err != nil {
		return nil, s.d.mapErr("list key protection", err)
	}
	out := make([]store.KeyProtection, len(rows))
	for i, r := range rows {
		out[i] = store.KeyProtection{KeyID: r.KeyID, Exempt: r.Exempt != 0, PausedAt: fromMS(r.PausedAt),
			WouldPauseAt: fromMS(r.WouldPauseAt), Reason: r.Reason, QuietUntil: fromMS(r.QuietUntil)}
	}
	return out, nil
}

// SetKeyExempt implements store.Protection.
func (s *Store) SetKeyExempt(ctx context.Context, keyID string, exempt bool) error {
	var v int64
	if exempt {
		v = 1
	}
	return s.write(ctx, "set key exempt", false, func(q *sqlcgen.Queries) error {
		return q.SetKeyExempt(ctx, sqlcgen.SetKeyExemptParams{KeyID: keyID, Exempt: v})
	})
}

// protect runs one conditional change of a key's row, making the row first.
func (s *Store) protect(ctx context.Context, op, keyID string, cfg bool, fn func(q *sqlcgen.Queries) (int64, error)) (bool, error) {
	var n int64
	err := s.write(ctx, op, cfg, func(q *sqlcgen.Queries) error {
		if err := q.EnsureKeyProtection(ctx, keyID); err != nil {
			return err
		}
		var err error
		n, err = fn(q)
		return err
	})
	return n > 0, err
}

// PauseKey implements store.Protection.
func (s *Store) PauseKey(ctx context.Context, keyID, reason string, at time.Time) (bool, error) {
	return s.protect(ctx, "pause key", keyID, true, func(q *sqlcgen.Queries) (int64, error) {
		return q.PauseKey(ctx, sqlcgen.PauseKeyParams{KeyID: keyID, Reason: reason, At: toMS(at)})
	})
}

// RecordWouldPause implements store.Protection.
func (s *Store) RecordWouldPause(ctx context.Context, keyID, reason string, at time.Time) (bool, error) {
	return s.protect(ctx, "record would pause", keyID, false, func(q *sqlcgen.Queries) (int64, error) {
		return q.RecordWouldPause(ctx, sqlcgen.RecordWouldPauseParams{KeyID: keyID, Reason: reason,
			At: toMS(at), NotSince: toMS(at.Add(-24 * time.Hour))})
	})
}

// ResumeKey implements store.Protection.
func (s *Store) ResumeKey(ctx context.Context, keyID string, quietUntil time.Time) (bool, error) {
	return s.protect(ctx, "resume key", keyID, true, func(q *sqlcgen.Queries) (int64, error) {
		return q.ResumeKey(ctx, sqlcgen.ResumeKeyParams{KeyID: keyID, QuietUntil: toMS(quietUntil)})
	})
}

// SaveKeyAddresses implements store.Protection. A row of a key that is gone is
// skipped.
func (s *Store) SaveKeyAddresses(ctx context.Context, rows []store.KeyAddress) error {
	var errs []error
	for _, r := range rows {
		err := s.write(ctx, "save key address", false, func(q *sqlcgen.Queries) error {
			return q.SaveKeyAddress(ctx, sqlcgen.SaveKeyAddressParams{KeyID: r.KeyID, Address: r.Address, At: toMS(r.FirstSeen)})
		})
		if err != nil && !errors.Is(err, store.ErrReference) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ListKeyAddresses implements store.Protection.
func (s *Store) ListKeyAddresses(ctx context.Context) ([]store.KeyAddress, error) {
	rows, err := s.r.ListKeyAddresses(ctx)
	if err != nil {
		return nil, s.d.mapErr("list key addresses", err)
	}
	out := make([]store.KeyAddress, len(rows))
	for i, r := range rows {
		out[i] = store.KeyAddress{KeyID: r.KeyID, Address: r.Address, FirstSeen: fromMS(r.FirstSeen), LastSeen: fromMS(r.LastSeen)}
	}
	return out, nil
}

// PruneKeyAddresses implements store.Protection.
func (s *Store) PruneKeyAddresses(ctx context.Context, before time.Time) error {
	return s.write(ctx, "prune key addresses", false, func(q *sqlcgen.Queries) error {
		return q.PruneKeyAddresses(ctx, toMS(before))
	})
}

func (s *Store) setSignalled(ctx context.Context, key, value string) error {
	return s.write(ctx, "set "+key, true, func(q *sqlcgen.Queries) error {
		return q.SetSetting(ctx, sqlcgen.SetSettingParams{Key: key, Value: value, UpdatedAt: s.now().UnixMilli()})
	})
}

// SetProtectMode implements store.Protection.
func (s *Store) SetProtectMode(ctx context.Context, mode string) error {
	return s.setSignalled(ctx, store.SettingProtectMode, mode)
}

// SetTrafficStopped implements store.Protection.
func (s *Store) SetTrafficStopped(ctx context.Context, at time.Time) error {
	v := ""
	if !at.IsZero() {
		v = strconv.FormatInt(at.UnixMilli(), 10)
	}
	return s.setSignalled(ctx, store.SettingTrafficStopped, v)
}

// TrafficBlocks implements store.Protection.
func (s *Store) TrafficBlocks(ctx context.Context) (store.TrafficBlocks, error) {
	var out store.TrafficBlocks
	get := func(k string) (string, error) {
		v, err := s.GetSetting(ctx, k)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	stopped, err := get(store.SettingTrafficStopped)
	if err != nil {
		return out, err
	}
	mode, err := get(store.SettingProtectMode)
	if err != nil {
		return out, err
	}
	out.Stopped, out.WatchAddresses = stopped != "", mode == store.ProtectRecord || mode == store.ProtectOn
	keys, err := s.ListKeyProtections(ctx)
	if err != nil {
		return out, err
	}
	for _, k := range keys {
		// A pause holds whatever the mode is now: only an admin resumes.
		if !k.PausedAt.IsZero() {
			out.Paused = append(out.Paused, k.KeyID)
		}
	}
	return out, nil
}
