package requestlog

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"log/slog"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"

	"github.com/zapway/zapway/internal/store/sqlstore"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// versionTable is separate from the config store's goose table: the two sets
// may share a database, and request_logs cannot run on SQLite.
const versionTable = "goose_request_logs_version"

const (
	// lockMigrate is the advisory lock class postgres.migrate uses, so the two
	// migration sets never run at once. lockPartitions guards partition DDL.
	// The second key of both is the schema.
	lockMigrate    = 0x7a770002
	lockPartitions = 0x7a770003
)

const schemaKey = "hashtext(COALESCE(current_schema(), ''))"

func migrate(ctx context.Context, db *sql.DB, log *slog.Logger) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1, "+schemaKey+")", lockMigrate); err != nil {
		return err
	}
	defer func() {
		// A lock left on a pooled connection would block the next replica.
		_, uerr := conn.ExecContext(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1, "+schemaKey+")", lockMigrate)
		err = errors.Join(err, uerr)
	}()
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	versions, err := database.NewStore(database.DialectPostgres, versionTable)
	if err != nil {
		return err
	}
	p, err := goose.NewProvider("", db, files, goose.WithStore(versions))
	if err != nil {
		return err
	}
	return sqlstore.Up(ctx, p, log)
}
