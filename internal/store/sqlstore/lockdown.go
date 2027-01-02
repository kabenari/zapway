package sqlstore

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func userSecurityFrom(r sqlcgen.UserSecurity) store.UserSecurity {
	return store.UserSecurity{UserID: r.UserID, TOTPSecret: r.TotpSecret, TOTPEnabled: r.TotpEnabled,
		TOTPLastStep: r.TotpLastStep, TOTPFailures: r.TotpFailures, SessionsEndedAt: fromMS(r.SessionsEndedAt)}
}

// GetUserSecurity implements store.Lockdown.
func (s *Store) GetUserSecurity(ctx context.Context, userID string) (store.UserSecurity, error) {
	row, err := s.r.GetUserSecurity(ctx, userID)
	out, err := one(s.d, "get user security", row, err, userSecurityFrom)
	if errors.Is(err, store.ErrNotFound) {
		return store.UserSecurity{UserID: userID}, nil
	}
	return out, err
}

// ListUserSecurity implements store.Lockdown.
func (s *Store) ListUserSecurity(ctx context.Context) ([]store.UserSecurity, error) {
	rows, err := s.r.ListUserSecurity(ctx)
	return many(s.d, "list user security", rows, err, userSecurityFrom)
}

// SaveTOTP implements store.Lockdown.
func (s *Store) SaveTOTP(ctx context.Context, userID, sealed string, enabled bool) error {
	return s.write(ctx, "save totp", false, func(q *sqlcgen.Queries) error {
		return q.SaveTOTP(ctx, sqlcgen.SaveTOTPParams{UserID: userID, TotpSecret: sealed, TotpEnabled: enabled})
	})
}

// CountTOTPAttempt implements store.Lockdown.
func (s *Store) CountTOTPAttempt(ctx context.Context, userID string) (bool, error) {
	return s.changed(ctx, "count totp attempt", func(q *sqlcgen.Queries) (int64, error) {
		return q.CountTOTPAttempt(ctx, sqlcgen.CountTOTPAttemptParams{UserID: userID, MaxFailures: store.MaxTOTPFailures})
	})
}

// UseTOTPStep implements store.Lockdown.
func (s *Store) UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error) {
	return s.changed(ctx, "use totp step", func(q *sqlcgen.Queries) (int64, error) {
		return q.UseTOTPStep(ctx, sqlcgen.UseTOTPStepParams{Step: step, UserID: userID})
	})
}

// SetRecoveryCodes implements store.Lockdown.
func (s *Store) SetRecoveryCodes(ctx context.Context, userID string, hashes []string) error {
	return s.write(ctx, "set recovery codes", false, func(q *sqlcgen.Queries) error {
		if err := q.DeleteRecoveryCodes(ctx, userID); err != nil {
			return err
		}
		for _, h := range hashes {
			if err := q.AddRecoveryCode(ctx, sqlcgen.AddRecoveryCodeParams{UserID: userID, CodeHash: h}); err != nil {
				return err
			}
		}
		return nil
	})
}

// UseRecoveryCode implements store.Lockdown.
func (s *Store) UseRecoveryCode(ctx context.Context, userID, hash string) (bool, error) {
	var used bool
	err := s.write(ctx, "use recovery code", false, func(q *sqlcgen.Queries) error {
		n, err := q.UseRecoveryCode(ctx, sqlcgen.UseRecoveryCodeParams{UserID: userID, CodeHash: hash})
		if err != nil || n == 0 {
			return err
		}
		used = true
		return q.ResetTOTPFailures(ctx, userID)
	})
	return used && err == nil, err
}

// CountRecoveryCodes implements store.Lockdown.
func (s *Store) CountRecoveryCodes(ctx context.Context, userID string) (int, error) {
	n, err := s.r.CountRecoveryCodes(ctx, userID)
	if err != nil {
		return 0, s.d.mapErr("count recovery codes", err)
	}
	return int(n), nil
}

// EndUserSessions implements store.Lockdown.
func (s *Store) EndUserSessions(ctx context.Context, userID string, at time.Time) error {
	return s.write(ctx, "end user sessions", false, func(q *sqlcgen.Queries) error {
		return q.EndUserSessions(ctx, sqlcgen.EndUserSessionsParams{UserID: userID, SessionsEndedAt: toMS(at)})
	})
}

// SavePasswordReset implements store.Lockdown.
func (s *Store) SavePasswordReset(ctx context.Context, hash, userID string, expires, now time.Time) error {
	return s.write(ctx, "save password reset", false, func(q *sqlcgen.Queries) error {
		if err := q.DeletePasswordResets(ctx, sqlcgen.DeletePasswordResetsParams{UserID: userID, Now: toMS(now)}); err != nil {
			return err
		}
		return q.AddPasswordReset(ctx, sqlcgen.AddPasswordResetParams{TokenHash: hash, UserID: userID, ExpiresAt: toMS(expires)})
	})
}

// GetPasswordReset implements store.Lockdown.
func (s *Store) GetPasswordReset(ctx context.Context, hash string, now time.Time) (string, error) {
	row, err := s.r.GetPasswordReset(ctx, hash)
	if err != nil {
		return "", s.d.mapErr("get password reset", err)
	}
	if row.ExpiresAt <= toMS(now) {
		return "", store.ErrNotFound
	}
	return row.UserID, nil
}

// TakePasswordReset implements store.Lockdown.
func (s *Store) TakePasswordReset(ctx context.Context, hash string, now time.Time) (bool, error) {
	return s.changed(ctx, "take password reset", func(q *sqlcgen.Queries) (int64, error) {
		return q.TakePasswordReset(ctx, sqlcgen.TakePasswordResetParams{TokenHash: hash, Now: toMS(now)})
	})
}

// DropPasswordResets implements store.Lockdown.
func (s *Store) DropPasswordResets(ctx context.Context, userID string) error {
	return s.write(ctx, "drop password resets", false, func(q *sqlcgen.Queries) error {
		return q.DeletePasswordResets(ctx, sqlcgen.DeletePasswordResetsParams{UserID: userID})
	})
}

// SetKeySources implements store.Lockdown. It signals a config change.
func (s *Store) SetKeySources(ctx context.Context, keyID string, sources []string) error {
	return s.write(ctx, "set key sources", true, func(q *sqlcgen.Queries) error {
		if len(sources) == 0 {
			return q.DeleteKeySources(ctx, keyID)
		}
		return q.SaveKeySources(ctx, sqlcgen.SaveKeySourcesParams{KeyID: keyID, Sources: strings.Join(sources, ",")})
	})
}

// ListKeySources implements store.Lockdown.
func (s *Store) ListKeySources(ctx context.Context) (map[string][]string, error) {
	rows, err := s.r.ListKeySources(ctx)
	if err != nil {
		return nil, s.d.mapErr("list key sources", err)
	}
	out := make(map[string][]string, len(rows))
	for _, r := range rows {
		out[r.KeyID] = strings.Split(r.Sources, ",")
	}
	return out, nil
}

// ClaimFindingAlert implements store.Lockdown.
func (s *Store) ClaimFindingAlert(ctx context.Context, orgID, id string, at time.Time) (bool, error) {
	return s.changed(ctx, "claim finding alert", func(q *sqlcgen.Queries) (int64, error) {
		return q.ClaimFindingAlert(ctx, sqlcgen.ClaimFindingAlertParams{At: toMS(at), OrgID: orgID, ID: id})
	})
}

// ReleaseFindingAlert implements store.Lockdown.
func (s *Store) ReleaseFindingAlert(ctx context.Context, orgID, id string) error {
	return s.write(ctx, "release finding alert", false, func(q *sqlcgen.Queries) error {
		return q.ReleaseFindingAlert(ctx, sqlcgen.ReleaseFindingAlertParams{OrgID: orgID, ID: id})
	})
}
