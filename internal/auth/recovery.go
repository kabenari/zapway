package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

const (
	recoveryCodes   = 10
	recoveryCodeLen = 15 // bytes: 120 bits, above the 112 NIST allows a fast hash for
)

// NewRecoveryCodes returns one-time codes to show once, in groups of four.
func NewRecoveryCodes() []string {
	out := make([]string, recoveryCodes)
	for i := range out {
		b := make([]byte, recoveryCodeLen)
		_, _ = rand.Read(b) // crypto/rand.Read never fails
		s := strings.ToLower(b32.EncodeToString(b))
		var groups []string
		for ; len(s) > 4; s = s[4:] {
			groups = append(groups, s[:4])
		}
		out[i] = strings.Join(append(groups, s), "-")
	}
	return out
}

// NormalizeRecoveryCode drops the spacing and case a person may change.
func NormalizeRecoveryCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToLower(code))
}

// HashRecoveryCode is the stored form of a user's code.
func HashRecoveryCode(userID, code string) string {
	sum := sha256.Sum256([]byte("zapway/recovery/v1\x00" + userID + "\x00" + NormalizeRecoveryCode(code)))
	return hex.EncodeToString(sum[:])
}

// NewResetToken returns a password reset token and its stored hash.
func NewResetToken() (token, hash string) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	token = base64.RawURLEncoding.EncodeToString(b[:])
	return token, HashResetToken(token)
}

// HashResetToken is the stored form of a reset token.
func HashResetToken(token string) string {
	sum := sha256.Sum256([]byte("zapway/reset/v1\x00" + token))
	return hex.EncodeToString(sum[:])
}
