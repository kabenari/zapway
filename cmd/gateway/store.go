package main

import (
	"context"
	"log/slog"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres"
	"github.com/zapway/zapway/internal/store/sqlite"
)

const (
	backendSQLite   = "sqlite"
	backendPostgres = "postgres"
)

// configStore is what startup needs beyond the store contract.
type configStore interface {
	store.Store
	SchemaVersion(ctx context.Context) (int64, error)
}

// openStore opens and migrates the backend the configuration selects, and
// names it.
func openStore(ctx context.Context, cfg config, log *slog.Logger) (configStore, string, error) {
	if !cfg.DatabaseURL.IsZero() {
		st, err := postgres.Open(ctx, postgres.Options{DSN: cfg.DatabaseURL.Reveal(), Logger: log})
		if err != nil {
			return nil, backendPostgres, err // not st: a nil pointer would be a non-nil interface
		}
		return st, backendPostgres, nil
	}
	st, err := sqlite.Open(ctx, sqlite.Options{Path: cfg.DBPath, Logger: log})
	if err != nil {
		return nil, backendSQLite, err
	}
	return st, backendSQLite, nil
}
