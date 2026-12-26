package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

func testMasterKey() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 3)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestSeedCreatesRoutableKey(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "gw.db")
	var out bytes.Buffer
	err := run(ctx, []string{"-db", db, "-base-url", "http://localhost:11434/v1", "-model", "llama3.2"}, func(string) string { return "" }, &out)
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	var key, slug string
	for line := range strings.SplitSeq(out.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "key:   "); ok {
			key = v
		}
		if v, ok := strings.CutPrefix(line, "model: "); ok {
			slug = v
		}
	}
	if !strings.HasPrefix(key, "gw-") || slug != "ollama/llama3.2" {
		t.Fatalf("output = %q", out.String())
	}

	st, err := sqlite.Open(ctx, sqlite.Options{Path: db})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	snap, err := snapshot.Build(context.Background(), st, nil, 1, time.Now())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	k, ok := snap.Key(secrets.HashKey(key))
	if !ok || k.Disabled {
		t.Fatal("printed key does not authenticate")
	}
	if _, err := st.GetPolicy(ctx, store.ScopeKey, k.ID); err != nil {
		t.Errorf("seed key has no limits, so the data plane refuses it: %v", err)
	}
	m, p, ok := snap.Model(k.OrgID, slug)
	if !ok || m.UpstreamID != "llama3.2" || p.Slug != "ollama" || p.BaseURL != "http://localhost:11434/v1" {
		t.Errorf("slug %q did not resolve: %+v %+v", slug, m, p)
	}
	if strings.Contains(string(p.Settings), "api_key") && len(p.Credentials) != 0 {
		t.Error("no credential expected without -api-key-env")
	}
}

func TestSeedWithAPIKeyEncryptsCredential(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "gw.db")
	env := map[string]string{"GW_MASTER_KEY": testMasterKey(), "UP_KEY": "sk-test-not-a-real-key"}
	var out bytes.Buffer
	if err := run(ctx, []string{"-db", db, "-api-key-env", "UP_KEY"}, func(k string) string { return env[k] }, &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(out.String(), "sk-test-not-a-real-key") {
		t.Error("provider key printed")
	}
	mk, err := secrets.ParseMasterKey(testMasterKey())
	if err != nil {
		t.Fatal(err)
	}
	c, err := secrets.NewCipher(mk)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, sqlite.Options{Path: db})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	snap, err := snapshot.Build(context.Background(), st, c, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	orgs, err := st.ListOrgs(ctx)
	if err != nil || len(orgs) != 1 {
		t.Fatalf("orgs = %v, %v", orgs, err)
	}
	if p, ok := snap.Provider(orgs[0].ID, "ollama"); ok && len(p.Credentials) == 1 && p.Credentials[0].Secret.Reveal() == "sk-test-not-a-real-key" {
		found = true
	}
	if !found {
		t.Error("credential did not round-trip through the cipher")
	}
}

func TestSeedAPIKeyNeedsMasterKey(t *testing.T) {
	db := filepath.Join(t.TempDir(), "gw.db")
	err := run(t.Context(), []string{"-db", db, "-api-key-env", "UP_KEY"}, func(k string) string {
		if k == "UP_KEY" {
			return "sk-test"
		}
		return ""
	}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "GW_MASTER_KEY") {
		t.Errorf("err = %v, want a GW_MASTER_KEY error", err)
	}
}
