package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/secrets"
)

// Password length bounds, in characters.
const (
	// MinPasswordLen is the shortest accepted password.
	MinPasswordLen = 12
	// MaxPasswordLen bounds the PBKDF2 input.
	MaxPasswordLen = 256
)

const (
	hashScheme        = "pbkdf2-sha256"
	saltLen           = 16
	keyLen            = 32
	defaultIterations = 600_000
	minIterations     = 1
	maxIterations     = 10_000_000
)

var (
	// ErrInvalidHash means a stored password hash is malformed.
	ErrInvalidHash = errors.New("auth: malformed password hash")
	// ErrPasswordPolicy means a password does not meet the length policy.
	ErrPasswordPolicy = errors.New("auth: password does not meet policy")
)

var b64 = base64.RawStdEncoding

// HasherOptions tunes a Hasher. Zero values mean the default.
type HasherOptions struct {
	// Iterations is the PBKDF2 cost for new hashes. Default 600_000 (the OWASP
	// 2023 floor for PBKDF2-HMAC-SHA256). Tests use 1_000.
	Iterations int
	// MaxConcurrent bounds concurrent hashes so a login flood cannot pin every
	// core. Default runtime.NumCPU().
	MaxConcurrent int
}

// Hasher hashes and verifies passwords with PBKDF2-HMAC-SHA256. It is safe for
// concurrent use.
type Hasher struct {
	iterations int
	sem        chan struct{}
}

// NewHasher returns a Hasher.
func NewHasher(o HasherOptions) *Hasher {
	if o.Iterations <= 0 {
		o.Iterations = defaultIterations
	}
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = runtime.NumCPU()
	}
	return &Hasher{iterations: o.Iterations, sem: make(chan struct{}, o.MaxConcurrent)}
}

// Iterations returns the cost used for new hashes.
func (h *Hasher) Iterations() int { return h.iterations }

// String never includes any password material.
func (h *Hasher) String() string { return "Hasher{iterations:" + strconv.Itoa(h.iterations) + "}" }

// ValidatePassword enforces the length policy. The error never contains the
// password.
func ValidatePassword(p secrets.Secret) error {
	n := utf8.RuneCountInString(p.Reveal())
	if n < MinPasswordLen {
		return fmt.Errorf("%w: at least %d characters required", ErrPasswordPolicy, MinPasswordLen)
	}
	if n > MaxPasswordLen {
		return fmt.Errorf("%w: at most %d characters allowed", ErrPasswordPolicy, MaxPasswordLen)
	}
	return nil
}

// acquire waits for a hashing slot, or ctx.
func (h *Hasher) acquire(ctx context.Context) error {
	select {
	case h.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hasher) release() { <-h.sem }

func derive(p secrets.Secret, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, p.Reveal(), salt, iter, keyLen)
}

// Hash returns "$pbkdf2-sha256$i=N$<b64 salt>$<b64 dk>" (standard base64, no
// padding) with a fresh random salt. It does not apply the length policy.
func (h *Hasher) Hash(ctx context.Context, p secrets.Secret) (string, error) {
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt: %w", err)
	}
	dk, err := derive(p, salt, h.iterations)
	if err != nil {
		return "", fmt.Errorf("auth: derive: %w", err)
	}
	return "$" + hashScheme + "$i=" + strconv.Itoa(h.iterations) + "$" + b64.EncodeToString(salt) + "$" + b64.EncodeToString(dk), nil
}

func parseHash(encoded string) (iter int, salt, dk []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 5 || parts[0] != "" || parts[1] != hashScheme {
		return 0, nil, nil, ErrInvalidHash
	}
	itStr, ok := strings.CutPrefix(parts[2], "i=")
	if !ok {
		return 0, nil, nil, ErrInvalidHash
	}
	iter, err = strconv.Atoi(itStr)
	if err != nil || iter < minIterations || iter > maxIterations {
		return 0, nil, nil, ErrInvalidHash
	}
	salt, err = b64.DecodeString(parts[3])
	if err != nil || len(salt) != saltLen {
		return 0, nil, nil, ErrInvalidHash
	}
	dk, err = b64.DecodeString(parts[4])
	if err != nil || len(dk) != keyLen {
		return 0, nil, nil, ErrInvalidHash
	}
	return iter, salt, dk, nil
}

// Verify compares in constant time. The iteration count is parsed from the
// stored hash and bounded, so a tampered row cannot burn unbounded CPU.
// needsRehash is true when the stored count is below the configured one.
func (h *Hasher) Verify(ctx context.Context, p secrets.Secret, encoded string) (ok, needsRehash bool, err error) {
	iter, salt, want, err := parseHash(encoded)
	if err != nil {
		return false, false, err
	}
	if err := h.acquire(ctx); err != nil {
		return false, false, err
	}
	defer h.release()
	got, err := derive(p, salt, iter)
	if err != nil {
		return false, false, fmt.Errorf("auth: derive: %w", err)
	}
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return false, false, nil
	}
	return true, iter < h.iterations, nil
}

var dummySalt = []byte("zapway-dummy-slt") // 16 bytes

// VerifyDummy burns one hash so that "unknown user" and "wrong password" take
// about the same time. It always returns false.
func (h *Hasher) VerifyDummy(ctx context.Context, p secrets.Secret) {
	if err := h.acquire(ctx); err != nil {
		return
	}
	defer h.release()
	_, _ = derive(p, dummySalt, h.iterations)
}
