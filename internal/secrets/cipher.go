package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
)

var (
	// ErrInvalidCiphertext means the stored string is not in the expected format.
	ErrInvalidCiphertext = errors.New("secrets: malformed ciphertext")
	// ErrUnknownKeyVersion means the ciphertext was written under a key version this process lacks.
	ErrUnknownKeyVersion = errors.New("secrets: ciphertext key version not available")
	// ErrDecrypt means wrong key, wrong AAD or tampered data. It is deliberately generic.
	ErrDecrypt = errors.New("secrets: decryption failed")
	// ErrEmptySecret means Encrypt was given an empty plaintext.
	ErrEmptySecret = errors.New("secrets: empty secret")
	// ErrSecretTooLarge means the plaintext exceeds MaxSecretSize.
	ErrSecretTooLarge = errors.New("secrets: secret too large")
)

// MaxSecretSize is the largest plaintext Encrypt accepts, in bytes. A Vertex
// service-account JSON is about 2.5 KiB.
const MaxSecretSize = 64 << 10

const (
	// credentialInfo is the HKDF info label. It is part of the stored-data
	// contract: changing it makes existing ciphertexts undecryptable.
	credentialInfo = "zapway/credentials/v1" //nolint:gosec // HKDF context label, not a credential
	aadPrefix      = "zapway/provider_credential/v1\x00"
	nonceSize      = 12
	tagSize        = 16
	// maxCiphertextLen bounds Decrypt input before decoding: a short "v<N>:"
	// header plus base64url of nonce + MaxSecretSize + tag.
	maxCiphertextLen = 16 + ((nonceSize+MaxSecretSize+tagSize)*4+2)/3
)

// Cipher encrypts and decrypts secrets with AES-256-GCM. It is safe for
// concurrent use.
type Cipher struct {
	aead    cipher.AEAD
	version int
	rand    io.Reader
}

// NewCipher derives the credential subkey with HKDF-SHA256 and builds the AEAD.
// It returns ErrMasterKeyMissing for an unset key.
func NewCipher(mk MasterKey) (*Cipher, error) {
	if !mk.IsSet() {
		return nil, ErrMasterKeyMissing
	}
	sub, err := hkdf.Key(sha256.New, mk.b[:], nil, credentialInfo, 32)
	if err != nil {
		return nil, fmt.Errorf("secrets: derive key: %w", err)
	}
	block, err := aes.NewCipher(sub)
	if err != nil {
		return nil, fmt.Errorf("secrets: new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secrets: new gcm: %w", err)
	}
	return &Cipher{aead: aead, version: CurrentKeyVersion, rand: rand.Reader}, nil
}

// KeyVersion returns the version stamped into new ciphertexts.
func (c *Cipher) KeyVersion() int { return c.version }

// Encrypt returns "v<keyversion>:<base64url-no-pad(nonce(12) || sealed)>". A
// fresh random nonce is drawn for every call. aad is authenticated but not
// stored; Decrypt must be given the same aad.
func (c *Cipher) Encrypt(plaintext Secret, aad []byte) (string, error) {
	pt := plaintext.Reveal()
	if pt == "" {
		return "", ErrEmptySecret
	}
	if len(pt) > MaxSecretSize {
		return "", ErrSecretTooLarge
	}
	nonce := make([]byte, nonceSize, nonceSize+len(pt)+tagSize)
	if _, err := io.ReadFull(c.rand, nonce); err != nil {
		return "", fmt.Errorf("secrets: encrypt: read nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(pt), aad)
	return "v" + strconv.Itoa(c.version) + ":" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt. Failures wrap ErrInvalidCiphertext,
// ErrUnknownKeyVersion or ErrDecrypt and never include plaintext, key material
// or the ciphertext.
func (c *Cipher) Decrypt(ciphertext string, aad []byte) (Secret, error) {
	if len(ciphertext) > maxCiphertextLen {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w", ErrInvalidCiphertext)
	}
	v, err := CiphertextKeyVersion(ciphertext)
	if err != nil {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w", err)
	}
	if v != c.version {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w: version %d", ErrUnknownKeyVersion, v)
	}
	_, body, _ := strings.Cut(ciphertext, ":")
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) < nonceSize+tagSize {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w", ErrInvalidCiphertext)
	}
	pt, err := c.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], aad)
	if err != nil {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w", ErrDecrypt)
	}
	return NewSecret(string(pt)), nil
}

// CiphertextKeyVersion parses only the "v<N>:" header, so callers can set
// store.ProviderCredential.KeyVersion from the ciphertext they hold and detect
// a credential written under a key version this process does not have.
func CiphertextKeyVersion(ciphertext string) (int, error) {
	head, _, ok := strings.Cut(ciphertext, ":")
	if !ok || len(head) < 2 || head[0] != 'v' {
		return 0, ErrInvalidCiphertext
	}
	digits := head[1:]
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, ErrInvalidCiphertext
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 1 {
		return 0, ErrInvalidCiphertext
	}
	return n, nil
}

// CredentialAAD binds a ciphertext to one credential row.
func CredentialAAD(credentialID string) []byte { return []byte(aadPrefix + credentialID) }

// String prints only the key version.
func (c *Cipher) String() string { return "Cipher{key_version:" + strconv.Itoa(c.version) + "}" }

// GoString prints only the key version.
func (c *Cipher) GoString() string { return c.String() }

// Format prints only the key version for every verb.
func (c *Cipher) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) }

// LogValue prints only the key version.
func (c *Cipher) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("key_version", c.version))
}
