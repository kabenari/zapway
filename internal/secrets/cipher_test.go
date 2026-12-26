package secrets_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
)

// knownAnswerCiphertext was produced once by this implementation with
// testKeyBytes, the nonce bytes 0xa0..0xab and aad CredentialAAD("cred_kat").
// It pins the stored format, the HKDF info string and the AAD prefix.
const knownAnswerCiphertext = "v1:oKGio6SlpqeoqaqriAwYo4KXFB9xLO8SK-EVtBhll_uulyRagjlJ-p4fCmAzCzQ8"

func TestRoundTrip(t *testing.T) {
	c := testCipher(t)
	sa := `{"type":"service_account","private_key":"` + strings.Repeat("A", 4000) + `"}`
	tests := []struct {
		name  string
		plain string
		aad   []byte
	}{
		{name: "short ascii", plain: "sk-test-abc", aad: nil},
		{name: "unicode", plain: "ключ-密钥-🔑", aad: nil},
		{name: "4 KiB service-account style JSON", plain: sa, aad: nil},
		{name: "max size", plain: strings.Repeat("x", secrets.MaxSecretSize), aad: nil},
		{name: "with credential AAD", plain: "sk-test-abc", aad: secrets.CredentialAAD("cred_1")},
		{name: "nil AAD", plain: "sk-test-abc", aad: nil},
		{name: "empty non-nil AAD", plain: "sk-test-abc", aad: []byte{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct, err := c.Encrypt(secrets.NewSecret(tt.plain), tt.aad)
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			got, err := c.Decrypt(ct, tt.aad)
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if got.Reveal() != tt.plain {
				t.Error("round trip changed the plaintext")
			}
		})
	}
}

func TestRoundTripAcrossCipherInstances(t *testing.T) {
	aad := secrets.CredentialAAD("cred_1")
	ct, err := testCipher(t).Encrypt(secrets.NewSecret("sk-test-abc"), aad)
	if err != nil {
		t.Fatal(err)
	}
	got, err := testCipher(t).Decrypt(ct, aad)
	if err != nil {
		t.Fatalf("Decrypt with a second cipher: %v", err)
	}
	if got.Reveal() != "sk-test-abc" {
		t.Error("plaintext mismatch")
	}
}

func TestNoPlaintextInCiphertext(t *testing.T) {
	c := testCipher(t)
	for _, plain := range []string{"sk-test-PLAINTEXT-0123456789", "AIzaSyFAKEFAKEFAKEFAKEFAKE", strings.Repeat("secret", 50)} {
		ct, err := c.Encrypt(secrets.NewSecret(plain), secrets.CredentialAAD("cred_1"))
		if err != nil {
			t.Fatal(err)
		}
		header := "v" + strconv.Itoa(c.KeyVersion()) + ":"
		if !strings.HasPrefix(ct, header) {
			t.Errorf("ciphertext lacks the %s header", header)
		}
		for name, form := range map[string]string{
			"plain":     plain,
			"base64":    base64.StdEncoding.EncodeToString([]byte(plain)),
			"base64url": base64.RawURLEncoding.EncodeToString([]byte(plain)),
			"hex":       hex.EncodeToString([]byte(plain)),
		} {
			if strings.Contains(ct, form) {
				t.Errorf("ciphertext contains the %s form of the plaintext", name)
			}
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ct, header))
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) < len(plain)+28 {
			t.Errorf("sealed length %d, want at least %d (plaintext + nonce + tag)", len(raw), len(plain)+28)
		}
	}
}

func TestEncryptNonceUnique(t *testing.T) {
	c := testCipher(t)
	seen := make(map[string]struct{}, 1000)
	for range 1000 {
		ct, err := c.Encrypt(secrets.NewSecret("same plaintext"), nil)
		if err != nil {
			t.Fatal(err)
		}
		seen[ct] = struct{}{}
	}
	if len(seen) != 1000 {
		t.Errorf("distinct ciphertexts = %d, want 1000", len(seen))
	}
}

func TestDecryptRejectsTampering(t *testing.T) {
	c := testCipher(t)
	const plain = "sk-test-PLAINTEXT-0123456789"
	aad := secrets.CredentialAAD("cred_1")
	good, err := c.Encrypt(secrets.NewSecret(plain), aad)
	if err != nil {
		t.Fatal(err)
	}
	header := "v" + strconv.Itoa(c.KeyVersion()) + ":"
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(good, header))
	if err != nil {
		t.Fatal(err)
	}
	flip := func(i int) string {
		b := bytes.Clone(body)
		b[i] ^= 0x01
		return header + base64.RawURLEncoding.EncodeToString(b)
	}

	tests := []struct {
		name string
		in   string
		want error
	}{
		{name: "flipped byte in nonce", in: flip(0), want: secrets.ErrDecrypt},
		{name: "flipped byte in body", in: flip(14), want: secrets.ErrDecrypt},
		{name: "flipped byte in tag", in: flip(len(body) - 1), want: secrets.ErrDecrypt},
		{name: "truncated to less than nonce and tag", in: header + base64.RawURLEncoding.EncodeToString(body[:20]), want: secrets.ErrInvalidCiphertext},
		{name: "truncated tag fails authentication", in: header + base64.RawURLEncoding.EncodeToString(body[:len(body)-1]), want: secrets.ErrDecrypt},
		{name: "bad base64", in: header + "!!!not-base64!!!", want: secrets.ErrInvalidCiphertext},
		{name: "missing colon", in: strings.TrimSuffix(header, ":") + strings.TrimPrefix(good, header), want: secrets.ErrInvalidCiphertext},
		{name: "missing v", in: "1:" + strings.TrimPrefix(good, header), want: secrets.ErrInvalidCiphertext},
		{name: "empty string", in: "", want: secrets.ErrInvalidCiphertext},
		{name: "non-numeric version", in: "vx:" + strings.TrimPrefix(good, header), want: secrets.ErrInvalidCiphertext},
		{name: "version 0", in: "v0:" + strings.TrimPrefix(good, header), want: secrets.ErrInvalidCiphertext},
		{name: "unknown key version", in: "v2:" + strings.TrimPrefix(good, header), want: secrets.ErrUnknownKeyVersion},
		{name: "over-long input", in: header + strings.Repeat("A", 200_000), want: secrets.ErrInvalidCiphertext},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.Decrypt(tt.in, aad)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want errors.Is %v", err, tt.want)
			}
			if !got.IsZero() {
				t.Error("returned a non-zero Secret alongside an error")
			}
			if strings.Contains(err.Error(), plain) || (len(tt.in) > 8 && strings.Contains(err.Error(), tt.in)) {
				t.Errorf("error text leaks plaintext or ciphertext: %q", err)
			}
		})
	}
}

func TestDecryptWrongKey(t *testing.T) {
	ct, err := testCipher(t).Encrypt(secrets.NewSecret("sk-test-abc"), nil)
	if err != nil {
		t.Fatal(err)
	}
	other := testKeyBytes()
	other[0] ^= 0xff
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(other))
	if err != nil {
		t.Fatal(err)
	}
	oc, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oc.Decrypt(ct, nil); !errors.Is(err, secrets.ErrUnknownKeyVersion) {
		t.Errorf("err = %v, want ErrUnknownKeyVersion", err)
	}
	// A legacy header names no key, so the failure is authentication.
	_, body, _ := strings.Cut(ct, ":")
	if _, err := oc.Decrypt("v1:"+body, nil); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("legacy header: err = %v, want ErrDecrypt", err)
	}
}

func TestDecryptWrongAAD(t *testing.T) {
	c := testCipher(t)
	ct, err := c.Encrypt(secrets.NewSecret("sk-test-abc"), secrets.CredentialAAD("cred_a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Decrypt(ct, secrets.CredentialAAD("cred_b")); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("other row's AAD: err = %v, want ErrDecrypt", err)
	}
	if _, err := c.Decrypt(ct, nil); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("nil AAD: err = %v, want ErrDecrypt", err)
	}
}

func TestEncryptRejectsEmptyAndOversize(t *testing.T) {
	c := testCipher(t)
	tests := []struct {
		name  string
		plain string
		want  error
	}{
		{name: "empty", plain: "", want: secrets.ErrEmptySecret},
		{name: "one byte over the limit", plain: strings.Repeat("x", secrets.MaxSecretSize+1), want: secrets.ErrSecretTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct, err := c.Encrypt(secrets.NewSecret(tt.plain), nil)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if ct != "" {
				t.Error("returned a ciphertext alongside an error")
			}
		})
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("entropy source down") }

func TestEncryptRandFailure(t *testing.T) {
	c := testCipher(t)
	c.SetRandForTest(failingReader{})
	ct, err := c.Encrypt(secrets.NewSecret("sk-test-abc"), nil)
	if err == nil {
		t.Fatal("err = nil, want error")
	}
	if ct != "" {
		t.Error("returned a ciphertext alongside an error")
	}
	if strings.Contains(err.Error(), "sk-test-abc") {
		t.Errorf("error leaks plaintext: %v", err)
	}
}

func TestCiphertextKeyVersion(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want int
		err  error
	}{
		{name: "v1 header", in: "v1:abcd", want: 1},
		{name: "v12 header", in: "v12:abcd", want: 12},
		{name: "empty", in: "", err: secrets.ErrInvalidCiphertext},
		{name: "no colon", in: "v1", err: secrets.ErrInvalidCiphertext},
		{name: "no v", in: "1:abcd", err: secrets.ErrInvalidCiphertext},
		{name: "bare v", in: "v:abcd", err: secrets.ErrInvalidCiphertext},
		{name: "signed version", in: "v+1:abcd", err: secrets.ErrInvalidCiphertext},
		{name: "zero version", in: "v0:abcd", err: secrets.ErrInvalidCiphertext},
		{name: "overflowing version", in: "v99999999999999999999999:abcd", err: secrets.ErrInvalidCiphertext},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := secrets.CiphertextKeyVersion(tt.in)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			if got != tt.want {
				t.Errorf("version = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestCiphertextKnownAnswer(t *testing.T) {
	got, err := testCipher(t).Decrypt(knownAnswerCiphertext, secrets.CredentialAAD("cred_kat"))
	if err != nil {
		t.Fatalf("Decrypt of the committed vector: %v", err)
	}
	if got.Reveal() != "sk-test-known-answer" {
		t.Error("committed vector decrypted to the wrong plaintext")
	}
}

func TestNewCipherUnsetKey(t *testing.T) {
	c, err := secrets.NewCipher(secrets.MasterKey{})
	if !errors.Is(err, secrets.ErrMasterKeyMissing) {
		t.Fatalf("err = %v, want ErrMasterKeyMissing", err)
	}
	if c != nil {
		t.Error("returned a cipher for an unset key")
	}
}

func TestCipherKeyVersion(t *testing.T) {
	got := testCipher(t).KeyVersion()
	if got <= secrets.LegacyKeyVersion || got != testCipher(t).KeyVersion() {
		t.Errorf("KeyVersion = %d, want a stable identifier above %d", got, secrets.LegacyKeyVersion)
	}
}

func TestCipherConcurrentUse(t *testing.T) {
	c := testCipher(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := range 8 {
		wg.Go(func() {
			aad := secrets.CredentialAAD(fmt.Sprintf("cred_%d", g))
			for i := range 100 {
				plain := fmt.Sprintf("sk-test-%d-%d", g, i)
				ct, err := c.Encrypt(secrets.NewSecret(plain), aad)
				if err != nil {
					errs <- err
					return
				}
				got, err := c.Decrypt(ct, aad)
				if err != nil {
					errs <- fmt.Errorf("goroutine %d iteration %d: decrypt: %w", g, i, err)
					return
				}
				if got.Reveal() != plain {
					errs <- fmt.Errorf("goroutine %d iteration %d: plaintext mismatch", g, i)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestCipherFormatsRedact(t *testing.T) {
	c := testCipher(t)
	outs := map[string]string{}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		outs["Sprintf "+verb] = fmt.Sprintf(verb, c)
	}
	var tb bytes.Buffer
	slog.New(slog.NewTextHandler(&tb, nil)).Info("m", "cipher", c)
	outs["slog"] = tb.String()

	for name, out := range outs {
		if !strings.Contains(out, "key_version") {
			t.Errorf("%s = %q, want key_version", name, out)
		}
		if strings.Contains(out, "aead") || strings.Contains(out, "0x") {
			t.Errorf("%s exposes internals: %q", name, out)
		}
	}
}
