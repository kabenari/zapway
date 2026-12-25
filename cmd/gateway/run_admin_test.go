package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// runAdmin runs the gateway once against dbPath with an already-cancelled
// context (it starts, then stops) and the given environment.
func runAdmin(t *testing.T, dbPath string, env map[string]string) (code int, stderr string) {
	t.Helper()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	args := []string{"-log-format", "text", "-data-addr", "127.0.0.1:0", "-admin-addr", "127.0.0.1:0", "-db-path", dbPath}
	var out, errb bytes.Buffer
	code = run(cancelled, args, envFrom(env), &out, &errb)
	return code, errb.String()
}

func adminsIn(t *testing.T, dbPath string) []store.User {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	orgs, err := st.ListOrgs(t.Context())
	if err != nil || len(orgs) == 0 {
		t.Fatalf("orgs = %v, %v", orgs, err)
	}
	users, err := st.ListUsers(t.Context(), orgs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return users
}

func TestRunAdminBootstrap(t *testing.T) {
	env := map[string]string{"GW_ADMIN_EMAIL": "boss@example.com", "GW_ADMIN_PASSWORD": testAdminPassword}

	t.Run("admin bootstrap creates the first admin and never prints the password", func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "gw.db")
		code, stderr := runAdmin(t, db, env)
		if code != 0 || !strings.Contains(stderr, "admin bootstrap") || !strings.Contains(stderr, "admin_created=true") {
			t.Fatalf("code = %d\n%s", code, stderr)
		}
		for _, secret := range []string{testAdminPassword, "boss@example.com"} {
			if strings.Contains(stderr, secret) {
				t.Errorf("stderr contains %q:\n%s", secret, stderr)
			}
		}
		if users := adminsIn(t, db); len(users) != 1 || users[0].Role != store.RoleAdmin {
			t.Errorf("users = %+v, want one admin", users)
		}
	})

	t.Run("second start does not recreate or change the admin", func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "gw.db")
		if code, stderr := runAdmin(t, db, env); code != 0 {
			t.Fatalf("first start: %d\n%s", code, stderr)
		}
		before := adminsIn(t, db)
		code, stderr := runAdmin(t, db, map[string]string{"GW_ADMIN_EMAIL": "other@example.com", "GW_ADMIN_PASSWORD": "a-different-long-password"})
		if code != 0 || strings.Contains(stderr, "admin_created") {
			t.Fatalf("second start: %d\n%s", code, stderr)
		}
		after := adminsIn(t, db)
		if len(after) != 1 || after[0].ID != before[0].ID || after[0].PasswordHash != before[0].PasswordHash || after[0].Email != before[0].Email {
			t.Errorf("admin changed: before %+v after %+v", before, after)
		}
	})

	t.Run("no admin and no credentials warns and still starts", func(t *testing.T) {
		code, stderr := runAdmin(t, filepath.Join(t.TempDir(), "gw.db"), nil)
		if code != 0 || !strings.Contains(stderr, "no admin user exists") || !strings.Contains(stderr, "gateway started") {
			t.Errorf("code = %d\n%s", code, stderr)
		}
	})

	t.Run("admin email without password exits 2", func(t *testing.T) {
		code, stderr := runAdmin(t, filepath.Join(t.TempDir(), "gw.db"), map[string]string{"GW_ADMIN_EMAIL": "boss@example.com"})
		if code != 2 || !strings.Contains(stderr, "must be set together") {
			t.Errorf("code = %d\n%s", code, stderr)
		}
	})
}
