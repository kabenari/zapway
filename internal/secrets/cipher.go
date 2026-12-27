package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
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
	credentialInfo = "zapway/credentials/v1"        //nolint:gosec // HKDF context label, not a credential
	keyVersionInfo = "zapway/master-key-version/v1" // also part of the stored-data contract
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
	keys []versionedAEAD // keys[0] is the current key, the only one that encrypts
	rand io.Reader
}

type versionedAEAD struct {
	version int
	aead    cipher.AEAD
}

// NewCipher derives the credential subkey with HKDF-SHA256 and builds the AEAD.
// It returns ErrMasterKeyMissing for an unset current key. Previous keys only
// decrypt, so values written before a rotation stay readable; unset ones are
// ignored.
func NewCipher(current MasterKey, previous ...MasterKey) (*Cipher, error) {
	if !current.IsSet() {
		return nil, ErrMasterKeyMissing
	}
	c := &Cipher{rand: rand.Reader}
	for _, mk := range append([]MasterKey{current}, previous...) {
		if !mk.IsSet() {
			continue
		}
		k, err := deriveAEAD(mk)
		if err != nil {
			return nil, err
		}
		c.keys = append(c.keys, k)
	}
	return c, nil
}

// keyVersion is the identifier of a master key, derived from the key itself so
// an operator has no number to keep in step. It is at least 2 (1 is
// LegacyKeyVersion) and fits a 32-bit signed column.
func keyVersion(mk MasterKey) (int, error) {
	b, err := hkdf.Key(sha256.New, mk.b[:], nil, keyVersionInfo, 4)
	if err != nil {
		return 0, fmt.Errorf("secrets: derive key version: %w", err)
	}
	v := int(binary.BigEndian.Uint32(b) & 0x7fffffff)
	if v <= LegacyKeyVersion {
		v += 2
	}
	return v, nil
}

func deriveAEAD(mk MasterKey) (versionedAEAD, error) {
	var none versionedAEAD
	version, err := keyVersion(mk)
	if err != nil {
		return none, err
	}
	sub, err := hkdf.Key(sha256.New, mk.b[:], nil, credentialInfo, 32)
	if err != nil {
		return none, fmt.Errorf("secrets: derive key: %w", err)
	}
	block, err := aes.NewCipher(sub)
	if err != nil {
		return none, fmt.Errorf("secrets: new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return none, fmt.Errorf("secrets: new gcm: %w", err)
	}
	return versionedAEAD{version: version, aead: aead}, nil
}

// KeyVersion returns the version stamped into new ciphertexts.
func (c *Cipher) KeyVersion() int { return c.keys[0].version }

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
	sealed := c.keys[0].aead.Seal(nonce, nonce, []byte(pt), aad)
	return "v" + strconv.Itoa(c.keys[0].version) + ":" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt with whichever configured key wrote the value. A
// LegacyKeyVersion value names no key, so each one is tried. Failures wrap ErrInvalidCiphertext,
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
	var candidates []cipher.AEAD
	for _, k := range c.keys {
		if v == LegacyKeyVersion || v == k.version {
			candidates = append(candidates, k.aead)
		}
	}
	if len(candidates) == 0 {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w: version %d", ErrUnknownKeyVersion, v)
	}
	_, body, _ := strings.Cut(ciphertext, ":")
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) < nonceSize+tagSize {
		return Secret{}, fmt.Errorf("secrets: decrypt: %w", ErrInvalidCiphertext)
	}
	for _, aead := range candidates {
		if pt, err := aead.Open(nil, raw[:nonceSize], raw[nonceSize:], aad); err == nil {
			return NewSecret(string(pt)), nil
		}
	}
	return Secret{}, fmt.Errorf("secrets: decrypt: %w", ErrDecrypt)
}

// sealAAD starts the authenticated data of Seal, so a sealed value can never be
// opened as a credential or the other way round.
const sealAAD = "zapway/sealed/v1\x00"

// maxSealedSize bounds what Seal accepts and Open decodes.
const maxSealedSize = 32 << 20

// Seal encrypts data of any size up to 32 MiB under the current key, bound to
// label (for example a row id and field), in Encrypt's format.
func (c *Cipher) Seal(plaintext []byte, label string) (string, error) {
	if len(plaintext) > maxSealedSize {
		return "", ErrSecretTooLarge
	}
	nonce := make([]byte, nonceSize, nonceSize+len(plaintext)+tagSize)
	if _, err := io.ReadFull(c.rand, nonce); err != nil {
		return "", fmt.Errorf("secrets: seal: read nonce: %w", err)
	}
	sealed := c.keys[0].aead.Seal(nonce, nonce, plaintext, []byte(sealAAD+label))
	return "v" + strconv.Itoa(c.keys[0].version) + ":" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open reverses Seal with whichever configured key wrote the value.
func (c *Cipher) Open(ciphertext, label string) ([]byte, error) {
	v, err := CiphertextKeyVersion(ciphertext)
	if err != nil || len(ciphertext) > 16+((nonceSize+maxSealedSize+tagSize)*4+2)/3 {
		return nil, fmt.Errorf("secrets: open: %w", ErrInvalidCiphertext)
	}
	_, body, _ := strings.Cut(ciphertext, ":")
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(raw) < nonceSize+tagSize {
		return nil, fmt.Errorf("secrets: open: %w", ErrInvalidCiphertext)
	}
	for _, k := range c.keys {
		if k.version != v {
			continue
		}
		pt, err := k.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], []byte(sealAAD+label))
		if err != nil {
			return nil, fmt.Errorf("secrets: open: %w", ErrDecrypt)
		}
		return pt, nil
	}
	return nil, fmt.Errorf("secrets: open: %w: version %d", ErrUnknownKeyVersion, v)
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
func (c *Cipher) String() string { return "Cipher{key_version:" + strconv.Itoa(c.KeyVersion()) + "}" }

// GoString prints only the key version.
func (c *Cipher) GoString() string { return c.String() }

// Format prints only the key version for every verb.
func (c *Cipher) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) }

// LogValue prints only the key version.
func (c *Cipher) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("key_version", c.KeyVersion()))
}
