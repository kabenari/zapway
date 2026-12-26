package secrets_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
)

func rotationKey(t *testing.T, b byte) secrets.MasterKey {
	t.Helper()
	k, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestCipherRotation(t *testing.T) {
	oldKey, newKey := rotationKey(t, 1), rotationKey(t, 2)
	mustCipher := func(cur secrets.MasterKey, prev ...secrets.MasterKey) *secrets.Cipher {
		c, err := secrets.NewCipher(cur, prev...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	oldC, newC := mustCipher(oldKey), mustCipher(newKey)
	both := mustCipher(newKey, oldKey)
	aad := secrets.CredentialAAD("cred_1")
	encrypt := func(c *secrets.Cipher) string {
		ct, err := c.Encrypt(secrets.NewSecret("sk-test-not-a-real-key"), aad)
		if err != nil {
			t.Fatal(err)
		}
		return ct
	}

	if oldC.KeyVersion() == newC.KeyVersion() || both.KeyVersion() != newC.KeyVersion() {
		t.Fatalf("key versions old=%d new=%d both=%d", oldC.KeyVersion(), newC.KeyVersion(), both.KeyVersion())
	}
	oldCT := encrypt(oldC)
	_, body, _ := strings.Cut(oldCT, ":")
	legacy := "v1:" + body // as written before rotation existed

	for name, ct := range map[string]string{"old": oldCT, "legacy": legacy, "new": encrypt(both)} {
		got, err := both.Decrypt(ct, aad)
		if err != nil || got.Reveal() != "sk-test-not-a-real-key" {
			t.Errorf("both keys, %s ciphertext: err = %v", name, err)
		}
	}
	if _, err := newC.Decrypt(oldCT, aad); !errors.Is(err, secrets.ErrUnknownKeyVersion) {
		t.Errorf("new key only, old ciphertext: err = %v", err)
	}
	if _, err := newC.Decrypt(legacy, aad); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("new key only, legacy ciphertext of the old key: err = %v", err)
	}
	if _, err := oldC.Decrypt(encrypt(both), aad); !errors.Is(err, secrets.ErrUnknownKeyVersion) {
		t.Errorf("old key only, new ciphertext: err = %v", err)
	}
}
