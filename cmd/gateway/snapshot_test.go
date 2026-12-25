package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// seedCredential stores one enabled provider credential, encrypted under
// masterKey, and returns the stored ciphertext so tests can check it never
// reaches the logs.
func seedCredential(t *testing.T, dbPath, masterKey string) (ciphertext string) {
	t.Helper()
	ctx := t.Context()
	mk, err := secrets.ParseMasterKey(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, sqlite.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	prov, err := st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: "openai", Type: "openai", Name: "OpenAI", BaseURL: "https://api.example.test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID(store.PrefixCredential)
	ct, err := c.Encrypt(secrets.NewSecret("sk-test-not-a-real-key"), secrets.CredentialAAD(id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCredential(ctx, store.ProviderCredential{ID: id, ProviderID: prov.ID, Label: "primary", Ciphertext: ct, KeyVersion: c.KeyVersion(), Weight: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return ct
}

func TestRunSnapshotCredentials(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	key := testMasterKey()

	tests := []struct {
		name       string
		env        string
		wantCode   int
		wantStderr []string
		notStderr  []string
	}{
		{
			name:       "stored credential without master key exits 1 and never prints ciphertext",
			env:        "",
			wantCode:   1,
			wantStderr: []string{"snapshot failed to build", "GW_MASTER_KEY", "1 enabled provider credentials"},
			notStderr:  []string{"gateway started"},
		},
		{
			name:       "stored credential with matching master key starts",
			env:        key,
			wantCode:   0,
			wantStderr: []string{"snapshot loaded", "snapshot_version=1", "providers=1", "gateway started"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "gw.db")
			ct := seedCredential(t, dbPath, key)
			getenv := func(k string) string {
				if k == "GW_MASTER_KEY" {
					return tt.env
				}
				return ""
			}
			args := []string{"-log-format", "text", "-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", dbPath}
			var stdout, stderr bytes.Buffer
			code := run(cancelled, args, getenv, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d\nstderr: %s", code, tt.wantCode, stderr.String())
			}
			for _, s := range tt.wantStderr {
				if !strings.Contains(stderr.String(), s) {
					t.Errorf("stderr missing %q:\n%s", s, stderr.String())
				}
			}
			for _, s := range tt.notStderr {
				if strings.Contains(stderr.String(), s) {
					t.Errorf("stderr contains %q:\n%s", s, stderr.String())
				}
			}
			for _, secret := range []string{ct, "sk-test-not-a-real-key", key} {
				if strings.Contains(stderr.String(), secret) || strings.Contains(stdout.String(), secret) {
					t.Errorf("output leaks secret material:\n%s", stderr.String())
				}
			}
		})
	}
}
