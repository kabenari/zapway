// Package sqlite is the SQLite (modernc, CGO-free, WAL) implementation of
// store.Store.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pressly/goose/v3"
	"modernc.org/sqlite" // registers the "sqlite" database/sql driver
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/migrations"
	"github.com/zapway/zapway/internal/store/sqlstore"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

const defaultBusyTimeout = 5 * time.Second

// Options configures Open.
type Options struct {
	// Path is the database file. Its parent directory is created (0o750); the
	// file and its WAL and SHM files are kept at 0o600.
	Path string
	// BusyTimeout is how long a connection waits on a lock. Default 5s.
	BusyTimeout time.Duration
	// Clock supplies timestamps. Default time.Now; tests inject a fake.
	Clock func() time.Time
	// Logger receives migration progress at info. Default discards.
	Logger *slog.Logger
}

// pools are the two handles of an open database.
type pools struct {
	wdb *sql.DB // single connection: in-process writers serialise
	rdb *sql.DB // query_only pool: WAL lets readers run beside the writer
}

// Store implements store.Store on SQLite.
type Store struct {
	*sqlstore.Store
	c pools
}

var _ store.Store = (*Store)(nil)

// Open creates the file if needed, applies all pending migrations, then opens
// the read and write pools. The returned Store implements store.Store.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if opts.Path == "" {
		return nil, errors.New("sqlite: open: empty path")
	}
	if opts.BusyTimeout <= 0 {
		opts.BusyTimeout = defaultBusyTimeout
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %q: %w", opts.Path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
		return nil, fmt.Errorf("sqlite: open %q: create directory: %w", opts.Path, err)
	}

	if err := restrictFiles(abs); err != nil {
		return nil, fmt.Errorf("sqlite: open %q: %w", opts.Path, err)
	}

	if err := migrate(ctx, abs, opts); err != nil {
		return nil, fmt.Errorf("sqlite: migrate %q: %w", opts.Path, err)
	}

	wdb, err := openDB(abs, opts.BusyTimeout, true)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open %q: %w", opts.Path, err)
	}
	wdb.SetMaxOpenConns(1)
	rdb, err := openDB(abs, opts.BusyTimeout, false)
	if err != nil {
		_ = wdb.Close()
		return nil, fmt.Errorf("sqlite: open %q: %w", opts.Path, err)
	}
	rdb.SetMaxOpenConns(max(4, runtime.NumCPU()))

	for _, db := range []*sql.DB{wdb, rdb} {
		if err := db.PingContext(ctx); err != nil {
			_ = wdb.Close()
			_ = rdb.Close()
			return nil, fmt.Errorf("sqlite: open %q: %w", opts.Path, err)
		}
	}

	return &Store{
		Store: sqlstore.New(sqlstore.Options{Write: wdb, Read: rdb, Clock: opts.Clock, Dialect: dialect{}}),
		c:     pools{wdb: wdb, rdb: rdb},
	}, nil
}

// fileMode is the permission of the database and its sidecar files: they hold
// key hashes, encrypted credentials and usage.
const fileMode = 0o600

// restrictFiles creates a missing database with fileMode, and tightens an
// existing database, WAL and SHM. SQLite gives new WAL and SHM files the
// database's mode. An existing file is deliberately not opened here: closing
// any descriptor of it drops this process's POSIX locks on it.
func restrictFiles(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode) //nolint:gosec // the operator names the database path
	switch {
	case err == nil:
		if err := f.Close(); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("create database: %w", err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check permissions: %w", err)
		}
		if info.Mode().Perm() == fileMode {
			continue
		}
		// Another process may remove a sidecar between Stat and Chmod.
		if err := os.Chmod(p, fileMode); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("restrict permissions: %w", err)
		}
	}
	return nil
}

// dsn builds a file: URI with net/url so paths containing spaces or "?" work.
// Pragmas go through modernc's _pragma parameter, which applies them to every
// pooled connection.
func dsn(absPath string, busy time.Duration, writer bool) string {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busy.Milliseconds()))
	if writer {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
		q.Set("_txlock", "immediate")
	} else {
		q.Add("_pragma", "query_only(1)")
	}
	u := url.URL{Scheme: "file", Path: absPath, RawQuery: q.Encode()}
	return u.String()
}

func openDB(absPath string, busy time.Duration, writer bool) (*sql.DB, error) {
	return sql.Open("sqlite", dsn(absPath, busy, writer))
}

// newProvider builds the goose provider over the embedded migrations.
func newProvider(db *sql.DB) (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectSQLite3, db, migrations.FS)
}

// migrate applies pending migrations on a short-lived handle. The writer pool
// has one connection and goose holds a connection during a run, so reusing the
// pool could deadlock; this handle is closed before the pools open.
func migrate(ctx context.Context, absPath string, opts Options) error {
	db, err := openDB(absPath, opts.BusyTimeout, true)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	p, err := newProvider(db)
	if err != nil {
		return err
	}
	return sqlstore.Up(ctx, p, opts.Logger)
}

// SchemaVersion returns the highest applied goose migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.c.rdb.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied = 1").Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("sqlite: schema version: %w", err)
	}
	return v, nil
}

// dialect is SQLite's side of sqlstore. The single writer connection already
// serialises writers, and the file has one gateway process.
type dialect struct{}

func (dialect) Name() string                              { return "sqlite" }
func (dialect) Wrap(db sqlcgen.DBTX) sqlcgen.DBTX         { return db }
func (dialect) LockWrites(context.Context, *sql.Tx) error { return nil }
func (dialect) Publish(context.Context, *sql.Tx) error    { return nil }

func (dialect) Classify(err error) error {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return nil
	}
	switch se.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return store.ErrConflict
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return store.ErrReference
	case sqlite3.SQLITE_CONSTRAINT_NOTNULL, sqlite3.SQLITE_CONSTRAINT_CHECK:
		return store.ErrInvalid
	}
	return nil
}
