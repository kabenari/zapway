// Package pgtest gives a test its own empty schema on the Postgres server named
// by ZW_TEST_POSTGRES_DSN. It is for tests only.
package pgtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
)

// EnvDSN is the variable holding the test server's postgres:// URL.
const EnvDSN = "ZW_TEST_POSTGRES_DSN"

// DSN creates a schema, drops it when the test ends, and returns a URL whose
// search_path is that schema. The test is skipped when EnvDSN is unset.
func DSN(t testing.TB) string {
	t.Helper()
	base := os.Getenv(EnvDSN)
	if base == "" {
		t.Skip(EnvDSN + " is not set")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal(EnvDSN + " must be a postgres:// URL")
	}
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatalf("open the test server: %v", err)
	}
	schema := "zw_test_" + strings.ToLower(rand.Text())
	if _, err := db.ExecContext(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		_ = db.Close()
		t.Fatalf("create schema: %v", err)
	}
	// Registered first, so it runs after the test's own cleanups have closed
	// their stores.
	t.Cleanup(func() {
		defer func() { _ = db.Close() }()
		if _, err := db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}
