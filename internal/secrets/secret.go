// Package secrets encrypts provider credentials with AES-256-GCM under a key
// derived from GW_MASTER_KEY, generates gw-… virtual keys, and hashes them.
//
// It does no I/O and imports only the standard library. The redacting types
// (Secret, MasterKey) guard against accidental disclosure through fmt, slog or
// JSON. They are not memory protection: Go strings cannot be zeroed and
// reflection can read unexported fields.
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
)

const redacted = "[redacted]"

// Secret holds a plaintext secret. Every formatter prints "[redacted]"; the
// value is available only through Reveal.
//
// Secret is a guard against accidents, not against a hostile debugger.
type Secret struct{ value string }

// NewSecret wraps v.
func NewSecret(v string) Secret { return Secret{value: v} }

// Reveal returns the plaintext.
func (s Secret) Reveal() string { return s.value }

// IsZero reports whether the secret is empty.
func (s Secret) IsZero() bool { return s.value == "" }

// String returns "[redacted]".
func (Secret) String() string { return redacted }

// GoString returns "[redacted]".
func (Secret) GoString() string { return redacted }

// Format prints "[redacted]" for every verb.
func (Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText returns "[redacted]".
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// MarshalJSON returns the JSON string "[redacted]".
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// UnmarshalJSON accepts a JSON string, so request structs can decode a secret.
func (s *Secret) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return errors.New("secrets: secret must be a JSON string")
	}
	s.value = v
	return nil
}
