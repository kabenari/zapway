package secrets

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"strings"
)

// KeyLiteralPrefix starts every virtual key.
const KeyLiteralPrefix = "gw-"

const (
	keyEntropyBytes = 32 // 256 bits; unpadded base32 gives 52 chars
	displayChars    = 6
)

var keyEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// GeneratedKey is returned once at key creation. Only Hash and Prefix are
// persisted.
type GeneratedKey struct {
	// Plaintext is "gw-" + 52 lowercase base32 chars; shown to the user once.
	Plaintext Secret
	// Hash is HashKey(plaintext): 64 lowercase hex chars (store.VirtualKey.KeyHash).
	Hash string
	// Prefix is DisplayPrefix(plaintext): "gw-" + first 6 body chars (store.VirtualKey.KeyPrefix).
	Prefix string
}

// GenerateKey creates a virtual key from 256 bits of crypto/rand.
func GenerateKey() (GeneratedKey, error) {
	var b [keyEntropyBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return GeneratedKey{}, fmt.Errorf("secrets: generate key: %w", err)
	}
	key := KeyLiteralPrefix + strings.ToLower(keyEncoding.EncodeToString(b[:]))
	return GeneratedKey{Plaintext: NewSecret(key), Hash: HashKey(key), Prefix: DisplayPrefix(key)}, nil
}

// HashKey returns the lowercase hex SHA-256 of key. It is unsalted on purpose:
// keys are 256-bit random and the hot path looks a key up by its hash, so the
// hash must be deterministic. Do not use it for human-chosen passwords.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// DisplayPrefix returns "gw-" plus the first 6 characters after it, or "" when
// key lacks the "gw-" prefix or has fewer than 6 characters after it.
func DisplayPrefix(key string) string {
	body, ok := strings.CutPrefix(key, KeyLiteralPrefix)
	if !ok || len(body) < displayChars {
		return ""
	}
	return KeyLiteralPrefix + body[:displayChars]
}

// HashEqual compares two hex hashes in constant time. Inputs of different
// length are unequal. Uppercase hex is not normalised and compares unequal,
// because the store keeps lowercase.
func HashEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
