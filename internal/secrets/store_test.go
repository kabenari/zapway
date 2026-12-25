package secrets_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// readDir returns the contents of every file in dir (.db, -wal, -shm), so a
// value that only sits in the WAL is found too.
func readDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // path built from t.TempDir
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = b
	}
	if len(files) == 0 {
		t.Fatal("no database files found; the scan would be vacuous")
	}
	return files
}

func anyContains(files map[string][]byte, needle string) bool {
	for _, b := range files {
		if bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

type fixture struct {
	dir      string
	path     string
	st       *sqlite.Store
	org      store.Org
	provider store.Provider
}

func openFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gw.db")
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = st.Close()
		}
	})
	org, err := st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	prov, err := st.CreateProvider(t.Context(), store.Provider{OrgID: org.ID, Slug: "openai-prod", Type: "openai", Name: "OpenAI", Enabled: true})
	if err != nil {
		t.Fatalf("CreateProvider: %v", err)
	}
	return &fixture{dir: dir, path: path, st: st, org: org, provider: prov}
}

func (f *fixture) close(t *testing.T) {
	t.Helper()
	if err := f.st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func (f *fixture) reopen(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: f.path, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// storeCredential encrypts plain under the row's own ID, as WI-10 must.
func storeCredential(t *testing.T, f *fixture, c *secrets.Cipher, plain string) (store.ProviderCredential, string) {
	t.Helper()
	id := store.NewID(store.PrefixCredential)
	ct, err := c.Encrypt(secrets.NewSecret(plain), secrets.CredentialAAD(id))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	ver, err := secrets.CiphertextKeyVersion(ct)
	if err != nil {
		t.Fatalf("CiphertextKeyVersion: %v", err)
	}
	cred, err := f.st.CreateCredential(t.Context(), store.ProviderCredential{
		ID: id, ProviderID: f.provider.ID, Label: "primary", Ciphertext: ct, KeyVersion: ver, Weight: 1, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	return cred, ct
}

func TestNoPlaintextInStoreFile(t *testing.T) {
	const plain = "sk-test-PLAINTEXT-0123456789"
	c := testCipher(t)
	f := openFixture(t)
	cred, ct := storeCredential(t, f, c, plain)

	forms := map[string]string{
		"plain":     plain,
		"base64":    base64.StdEncoding.EncodeToString([]byte(plain)),
		"base64url": base64.RawURLEncoding.EncodeToString([]byte(plain)),
		"hex":       hex.EncodeToString([]byte(plain)),
	}
	scan := func(stage string, files map[string][]byte) {
		t.Helper()
		for name, form := range forms {
			if anyContains(files, form) {
				t.Errorf("%s: database files contain the %s form of the plaintext", stage, name)
			}
		}
		if !anyContains(files, ct) {
			t.Errorf("%s: ciphertext not found in the database files; the scan is vacuous", stage)
		}
	}

	// While open the row may still sit in the WAL; after Close it is checkpointed.
	scan("before close", readDir(t, f.dir))
	f.close(t)
	files := readDir(t, f.dir)
	scan("after close", files)
	if !anyContains(files, "openai-prod") {
		t.Error("fixture rows not found; the scan is reading the wrong files")
	}

	st := f.reopen(t)
	got, err := st.GetCredential(t.Context(), cred.ID)
	if err != nil {
		t.Fatalf("GetCredential: %v", err)
	}
	if got.KeyVersion != secrets.CurrentKeyVersion {
		t.Errorf("KeyVersion = %d, want %d", got.KeyVersion, secrets.CurrentKeyVersion)
	}
	pt, err := c.Decrypt(got.Ciphertext, secrets.CredentialAAD(got.ID))
	if err != nil {
		t.Fatalf("Decrypt after store round trip: %v", err)
	}
	if pt.Reveal() != plain {
		t.Error("store round trip changed the plaintext")
	}

	// The WI-2 redaction of the stored row still holds.
	var lb bytes.Buffer
	slog.New(slog.NewTextHandler(&lb, nil)).Info("cred", "credential", got)
	for name, out := range map[string]string{
		"Sprint": fmt.Sprint(got), "Sprintf %+v": fmt.Sprintf("%+v", got),
		"Sprintf %#v": fmt.Sprintf("%#v", got), "slog": lb.String(),
	} {
		if strings.Contains(out, got.Ciphertext) {
			t.Errorf("%s of the fetched credential contains the ciphertext", name)
		}
	}
}

func TestNoPlaintextVirtualKeyInStoreFile(t *testing.T) {
	f := openFixture(t)
	gk, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	plain := gk.Plaintext.Reveal()
	if _, err := f.st.CreateVirtualKey(t.Context(), store.VirtualKey{OrgID: f.org.ID, Name: "ci", KeyHash: gk.Hash, KeyPrefix: gk.Prefix}); err != nil {
		t.Fatalf("CreateVirtualKey: %v", err)
	}

	check := func(stage string, files map[string][]byte) {
		t.Helper()
		body := plain[len(gk.Prefix):] // the 46 characters after the displayed part
		for name, needle := range map[string]string{"full key": plain, "body after the display prefix": body} {
			if anyContains(files, needle) {
				t.Errorf("%s: database files contain the %s", stage, name)
			}
		}
		if !anyContains(files, gk.Hash) {
			t.Errorf("%s: hash not found; the scan is vacuous", stage)
		}
		if !anyContains(files, gk.Prefix) {
			t.Errorf("%s: prefix not found; the scan is vacuous", stage)
		}
	}
	check("before close", readDir(t, f.dir))
	f.close(t)
	check("after close", readDir(t, f.dir))

	st := f.reopen(t)
	got, err := st.GetVirtualKeyByHash(t.Context(), secrets.HashKey(plain))
	if err != nil {
		t.Fatalf("GetVirtualKeyByHash(HashKey(plaintext)): %v", err)
	}
	if got.KeyPrefix != gk.Prefix || !secrets.HashEqual(got.KeyHash, gk.Hash) {
		t.Error("fetched key does not match the generated hash and prefix")
	}
	if _, err := st.GetVirtualKeyByHash(t.Context(), gk.Prefix); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("lookup by display prefix: err = %v, want store.ErrNotFound", err)
	}
	if _, err := st.GetVirtualKeyByHash(t.Context(), plain); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("lookup by plaintext key: err = %v, want store.ErrNotFound", err)
	}
}

func TestRoundTripCredentialMovedBetweenRowsFails(t *testing.T) {
	c := testCipher(t)
	f := openFixture(t)
	a, ctA := storeCredential(t, f, c, "sk-test-credential-a")

	// Someone with write access to the database copies A's ciphertext onto row B.
	b, err := f.st.CreateCredential(t.Context(), store.ProviderCredential{
		ProviderID: f.provider.ID, Label: "other", Ciphertext: ctA, KeyVersion: 1, Weight: 1, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := c.Decrypt(b.Ciphertext, secrets.CredentialAAD(b.ID)); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("moved ciphertext under row B's AAD: err = %v, want ErrDecrypt", err)
	}
	if got, err := c.Decrypt(a.Ciphertext, secrets.CredentialAAD(a.ID)); err != nil || got.Reveal() != "sk-test-credential-a" {
		t.Errorf("original row no longer decrypts: %v", err)
	}
}
