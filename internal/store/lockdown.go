package store

import (
	"context"
	"time"
)

// SettingRequireTwoStep is the instance setting that makes local users set up
// two-step login before they can do anything else. "on" requires it.
const SettingRequireTwoStep = "security.require_two_step"

// MaxTOTPFailures is how many authenticator codes in a row may be wrong before
// the authenticator is refused (NIST SP 800-63B 3.2.2).
const MaxTOTPFailures = 100

// UserSecurity is a user's second factor and session cut-off. A user without a
// row has the zero value.
type UserSecurity struct {
	UserID string
	// TOTPSecret is sealed with the master key. It is set but not enabled while
	// enrolment waits for the first code.
	TOTPSecret   string
	TOTPEnabled  bool
	TOTPLastStep int64
	TOTPFailures int64
	// SessionsEndedAt ends every session created at or before it.
	SessionsEndedAt time.Time
}

// Lockdown keeps second factors, recovery codes, password reset tokens, the
// source addresses of keys and which findings were sent. No method takes or
// returns a secret in clear text.
type Lockdown interface {
	// GetUserSecurity returns the zero value, and no error, for no row.
	GetUserSecurity(ctx context.Context, userID string) (UserSecurity, error)
	ListUserSecurity(ctx context.Context) ([]UserSecurity, error)
	// SaveTOTP replaces the authenticator secret and resets its counters. An
	// empty secret removes it.
	SaveTOTP(ctx context.Context, userID, sealed string, enabled bool) error
	// CountTOTPAttempt counts one attempt before the code is checked and
	// reports false when MaxTOTPFailures have failed in a row.
	CountTOTPAttempt(ctx context.Context, userID string) (bool, error)
	// UseTOTPStep marks a time step used, once: false means this step or a
	// later one was used before. Success clears the failure count.
	UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error)
	// SetRecoveryCodes replaces the user's code hashes.
	SetRecoveryCodes(ctx context.Context, userID string, hashes []string) error
	// UseRecoveryCode removes a code and reports whether it was there. Success
	// clears the authenticator failure count.
	UseRecoveryCode(ctx context.Context, userID, hash string) (bool, error)
	CountRecoveryCodes(ctx context.Context, userID string) (int, error)
	EndUserSessions(ctx context.Context, userID string, at time.Time) error

	// SavePasswordReset stores a token hash and drops the user's older ones and
	// every expired one.
	SavePasswordReset(ctx context.Context, hash, userID string, expires, now time.Time) error
	// GetPasswordReset returns the user of an unexpired token, or ErrNotFound.
	GetPasswordReset(ctx context.Context, hash string, now time.Time) (string, error)
	// TakePasswordReset removes an unexpired token and reports whether this
	// call removed it.
	TakePasswordReset(ctx context.Context, hash string, now time.Time) (bool, error)

	// DropPasswordResets removes a user's reset tokens.
	DropPasswordResets(ctx context.Context, userID string) error

	// SetKeySources replaces a key's allowed source prefixes; none allows any
	// address.
	SetKeySources(ctx context.Context, keyID string, sources []string) error
	// ListKeySources returns the prefixes of every key that has any.
	ListKeySources(ctx context.Context) (map[string][]string, error)

	// ClaimFindingAlert marks an open, unsent finding as sent and reports true.
	ClaimFindingAlert(ctx context.Context, orgID, id string, at time.Time) (bool, error)
	// ReleaseFindingAlert makes it unsent again.
	ReleaseFindingAlert(ctx context.Context, orgID, id string) error
}
