package main

import (
	"path/filepath"
	"testing"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func TestReencryptCoversAlertChannels(t *testing.T) {
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	key := func(s string) secrets.MasterKey {
		k, err := secrets.ParseMasterKey(s)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	oldKey, newKey := key(testMasterKey()), key("CAkKCwwNDg8QERITFBUWFxgZGhscHR4fICEiIyQlJic=")
	before, err := secrets.NewCipher(oldKey)
	if err != nil {
		t.Fatal(err)
	}
	org, err := st.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := before.Seal([]byte(`{"url":"u"}`), alerts.SecretLabel("alch_1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAlertChannel(t.Context(), store.AlertChannel{ID: "alch_1", OrgID: org.ID, Name: "n", Type: "slack",
		Config: "{}", Secret: sealed}); err != nil {
		t.Fatal(err)
	}
	both, err := secrets.NewCipher(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if changed, total, err := reencryptCredentials(t.Context(), st, both); err != nil || changed != 1 || total != 1 {
		t.Fatalf("reencrypt = %d, %d, %v", changed, total, err)
	}
	after, err := secrets.NewCipher(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.GetAlertChannel(t.Context(), "alch_1")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := secrets.CiphertextKeyVersion(c.Secret); err != nil || v != after.KeyVersion() {
		t.Fatalf("key version = %d, %v", v, err)
	}
	if plain, err := after.Open(c.Secret, alerts.SecretLabel(c.ID)); err != nil || string(plain) != `{"url":"u"}` {
		t.Fatalf("open = %q, %v", plain, err)
	}
}
