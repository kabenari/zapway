package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store/postgres/pgtest"
)

func TestOpenStoreSelectsTheBackend(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	sqliteCfg, _, err := parseConfig([]string{"-db-path", t.TempDir() + "/gw.db"}, func(string) string { return "" }, &strings.Builder{})
	if err != nil {
		t.Fatal(err)
	}
	st, backend, err := openStore(t.Context(), sqliteCfg, log)
	if err != nil || backend != backendSQLite {
		t.Fatalf("openStore = %q, %v, want sqlite", backend, err)
	}
	_ = st.Close()

	dsn := pgtest.DSN(t)
	pgCfg, _, err := parseConfig(nil, func(k string) string {
		if k == "GW_DATABASE_URL" {
			return dsn
		}
		return ""
	}, &strings.Builder{})
	if err != nil {
		t.Fatal(err)
	}
	st, backend, err = openStore(t.Context(), pgCfg, log)
	if err != nil || backend != backendPostgres {
		t.Fatalf("openStore = %q, %v, want postgres", backend, err)
	}
	defer func() { _ = st.Close() }()
	if v, err := st.SchemaVersion(t.Context()); err != nil || v != 24 {
		t.Fatalf("SchemaVersion = %d, %v", v, err)
	}
}
