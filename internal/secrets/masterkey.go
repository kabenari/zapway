package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// LegacyKeyVersion is the version of every value written before master key
// rotation existed. It does not identify a key.
const LegacyKeyVersion = 1

const masterKeySize = 32

var (
	// ErrMasterKeyMissing means no master key is set.
	ErrMasterKeyMissing = errors.New("secrets: master key not set")
	// ErrInvalidMasterKey means the master key is malformed.
	ErrInvalidMasterKey = errors.New("secrets: invalid master key")
)

// MasterKey is the 32-byte root secret. The zero value is "not set".
type MasterKey struct {
	b   [masterKeySize]byte
	set bool
}

// ParseMasterKey parses the GW_MASTER_KEY value: standard base64 (padded) of
// exactly 32 random bytes, surrounding whitespace trimmed. Generate one with
// `openssl rand -base64 32`. Errors wrap ErrInvalidMasterKey (or
// ErrMasterKeyMissing for an empty value) and never contain any part of the
// input.
func ParseMasterKey(s string) (MasterKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return MasterKey{}, ErrMasterKeyMissing
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return MasterKey{}, fmt.Errorf("%w: not valid base64; generate one with: openssl rand -base64 32", ErrInvalidMasterKey)
	}
	if len(raw) != masterKeySize {
		return MasterKey{}, fmt.Errorf("%w: want %d bytes, got %d; generate one with: openssl rand -base64 32", ErrInvalidMasterKey, masterKeySize, len(raw))
	}
	if bytes.Equal(raw, make([]byte, masterKeySize)) {
		return MasterKey{}, fmt.Errorf("%w: all-zero key", ErrInvalidMasterKey)
	}
	var k MasterKey
	copy(k.b[:], raw)
	k.set = true
	return k, nil
}

// IsSet reports whether the key holds a value.
func (k MasterKey) IsSet() bool { return k.set }

// String returns "[redacted]".
func (MasterKey) String() string { return redacted }

// GoString returns "[redacted]".
func (MasterKey) GoString() string { return redacted }

// Format prints "[redacted]" for every verb.
func (MasterKey) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// LogValue implements slog.LogValuer.
func (MasterKey) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText returns "[redacted]".
func (MasterKey) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// MarshalJSON returns the JSON string "[redacted]".
func (MasterKey) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }
