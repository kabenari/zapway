package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 default; authenticator apps expect it, and HMAC-SHA-1 is not affected by SHA-1 collisions
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// TOTP parameters (RFC 6238 defaults, which every authenticator app accepts).
const (
	totpStep   = 30 * time.Second
	totpDigits = 6
	totpSkew   = 1  // steps accepted either side of now, for clock drift
	totpKeyLen = 20 // the HMAC-SHA-1 output length, as RFC 6238 recommends
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns a fresh authenticator secret in base32.
func NewTOTPSecret() string {
	b := make([]byte, totpKeyLen)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	return b32.EncodeToString(b)
}

// TOTPURL is the otpauth URL an authenticator app imports.
func TOTPURL(secret, account string) string {
	u := url.URL{Scheme: "otpauth", Host: "totp", Path: "/zapway:" + account,
		RawQuery: url.Values{"secret": {secret}, "issuer": {"zapway"}}.Encode()}
	return u.String()
}

// hotp is RFC 4226 with the given number of digits.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, v%mod)
}

// IsTOTPCode reports whether s has the form of an authenticator code.
func IsTOTPCode(s string) bool {
	if len(s) != totpDigits {
		return false
	}
	return strings.Trim(s, "0123456789") == ""
}

// TOTPCode is the code for secret at t.
func TOTPCode(secret string, t time.Time) (string, error) {
	key, err := b32.DecodeString(secret)
	if err != nil {
		return "", fmt.Errorf("auth: authenticator secret: %w", err)
	}
	return hotp(key, uint64(t.Unix())/uint64(totpStep/time.Second), totpDigits), nil //nolint:gosec // the clock is after 1970
}

// VerifyTOTP returns the time step code belongs to, allowing one step either
// side of now. The caller must accept each step only once.
func VerifyTOTP(secret, code string, now time.Time) (step int64, ok bool) {
	key, err := b32.DecodeString(secret)
	if err != nil || !IsTOTPCode(code) {
		return 0, false
	}
	cur := now.Unix() / int64(totpStep/time.Second)
	for s := cur - totpSkew; s <= cur+totpSkew; s++ {
		if subtle.ConstantTimeCompare([]byte(hotp(key, uint64(s), totpDigits)), []byte(code)) == 1 { //nolint:gosec // s is a positive step number
			step, ok = s, true
		}
	}
	return step, ok
}
