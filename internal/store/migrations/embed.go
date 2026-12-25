// Package migrations embeds the goose SQL migrations shared by every store
// backend. The SQL is written in the subset SQLite and Postgres both support.
package migrations

import "embed"

// FS holds the migration files at its root.
//
//go:embed *.sql
var FS embed.FS
