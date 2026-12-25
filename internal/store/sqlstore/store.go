// Package sqlstore implements store.Store over database/sql, once for every
// SQL backend. The sqlite and postgres packages open the database and supply a
// Dialect.
//
// Config writes are serialised: InTx and every write to a config table hold
// the backend's write lock, so a read-then-write inside InTx cannot race
// another writer, in this process or another one.
package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Dialect is what differs between SQL backends.
type Dialect interface {
	// Name prefixes errors, for example "sqlite".
	Name() string
	// Wrap adapts the generated queries, written with ? placeholders.
	Wrap(db sqlcgen.DBTX) sqlcgen.DBTX
	// Classify returns the store sentinel for a driver error, or nil.
	Classify(err error) error
	// LockWrites blocks other config writers until tx ends.
	LockWrites(ctx context.Context, tx *sql.Tx) error
	// Publish tells other processes about a config write once tx commits.
	Publish(ctx context.Context, tx *sql.Tx) error
}

// Options configures New. Every field is required.
type Options struct {
	// Write runs transactions; Read serves reads and may be the same pool.
	Write, Read *sql.DB
	// Clock supplies timestamps.
	Clock   func() time.Time
	Dialect Dialect
}

// core is the state shared by a Store and its transactional views.
type core struct {
	wdb, rdb *sql.DB
	clock    func() time.Time
	notif    *notifier

	closeOnce sync.Once
	closeErr  error
}

// txState is set on a transactional view returned to an InTx callback.
type txState struct {
	tx    *sql.Tx
	dirty bool // a config-store table was written; signal after commit
}

// Store implements store.Store.
type Store struct {
	c  *core
	d  dialect
	w  *sqlcgen.Queries
	r  *sqlcgen.Queries
	tx *txState
}

var _ store.Store = (*Store)(nil)

// New returns a Store over an already migrated database. The Store owns the
// pools and Close closes them.
func New(o Options) *Store {
	c := &core{wdb: o.Write, rdb: o.Read, clock: o.Clock, notif: newNotifier()}
	d := dialect{o.Dialect}
	return &Store{c: c, d: d, w: sqlcgen.New(d.Wrap(o.Write)), r: sqlcgen.New(d.Wrap(o.Read))}
}

// Up applies pending migrations. It refuses a database whose schema is newer
// than the embedded migrations.
func Up(ctx context.Context, p *goose.Provider, log *slog.Logger) error {
	current, err := p.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	sources := p.ListSources()
	if len(sources) == 0 {
		return errors.New("no migrations embedded")
	}
	if latest := sources[len(sources)-1].Version; current > latest {
		return fmt.Errorf("database schema version %d is newer than this binary supports (%d); refusing to downgrade", current, latest)
	}
	results, err := p.Up(ctx)
	for _, r := range results {
		log.Info("migration applied", "version", r.Source.Version, "duration_ms", r.Duration.Milliseconds())
	}
	return err
}

// Signal notifies this Store's Changes subscribers. A backend calls it for a
// write made by another process.
func (s *Store) Signal() { s.c.notif.signal() }

// Ping verifies both pools can reach the database.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.c.wdb.PingContext(ctx); err != nil {
		return fmt.Errorf("%s: ping: %w", s.d.Name(), err)
	}
	if err := s.c.rdb.PingContext(ctx); err != nil {
		return fmt.Errorf("%s: ping: %w", s.d.Name(), err)
	}
	return nil
}

// Close closes the pools and every open Changes channel. It is idempotent.
func (s *Store) Close() error {
	if s.tx != nil {
		return fmt.Errorf("%s: Close called on a transaction view", s.d.Name())
	}
	s.c.closeOnce.Do(func() {
		s.c.notif.closeAll()
		if s.c.rdb != s.c.wdb {
			s.c.closeErr = s.c.rdb.Close()
		}
		s.c.closeErr = errors.Join(s.c.closeErr, s.c.wdb.Close())
	})
	return s.c.closeErr
}

// InTx runs fn against a transactional view. It commits when fn returns nil
// and rolls back on an error or a panic. The change signal fires once, after
// the commit. A nested call joins the outer transaction. A write that fails
// inside fn leaves the transaction usable.
func (s *Store) InTx(ctx context.Context, fn func(tx store.Store) error) error {
	if s.tx != nil {
		return fn(s)
	}
	return s.transact(ctx, "tx", true, func(tx *sql.Tx) (bool, error) {
		q := sqlcgen.New(s.d.Wrap(tx))
		view := &Store{c: s.c, d: s.d, w: q, r: q, tx: &txState{tx: tx}}
		err := fn(view)
		return view.tx.dirty, err
	})
}

// transact runs fn in a new transaction, taking the write lock first when lock
// is set. When fn reports a config write, other processes are told as part of
// the commit and local subscribers after it. fn's error is returned as is.
func (s *Store) transact(ctx context.Context, op string, lock bool, fn func(tx *sql.Tx) (changed bool, err error)) error {
	tx, err := s.c.wdb.BeginTx(ctx, nil)
	if err != nil {
		return s.d.mapErr("begin "+op, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback() // also runs when fn panics
		}
	}()
	if lock {
		if err := s.d.LockWrites(ctx, tx); err != nil {
			return s.d.mapErr("lock "+op, err)
		}
	}
	changed, err := fn(tx)
	if err != nil {
		return err
	}
	if changed {
		if err := s.d.Publish(ctx, tx); err != nil {
			return s.d.mapErr("publish "+op, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return s.d.mapErr("commit "+op, err)
	}
	committed = true
	if changed {
		s.c.notif.signal()
	}
	return nil
}

// Changes returns a coalesced change signal. See store.Store.Changes.
func (s *Store) Changes(ctx context.Context) <-chan struct{} {
	return s.c.notif.subscribe(ctx)
}

// write runs fn in a write transaction (or in the caller's InTx transaction).
// cfg marks a write to a config-store table, which takes the write lock and
// emits a change signal after the commit.
func (s *Store) write(ctx context.Context, op string, cfg bool, fn func(q *sqlcgen.Queries) error) error {
	if s.tx != nil {
		if err := s.tx.savepoint(ctx, func() error { return fn(s.w) }); err != nil {
			return s.d.mapErr(op, err)
		}
		if cfg {
			s.tx.dirty = true
		}
		return nil
	}
	return s.transact(ctx, op, cfg, func(tx *sql.Tx) (bool, error) {
		return cfg, s.d.mapErr(op, fn(sqlcgen.New(s.d.Wrap(tx))))
	})
}

// savepoint makes a failed statement undo only itself. Postgres would
// otherwise abort the whole transaction.
func (t *txState) savepoint(ctx context.Context, fn func() error) error {
	if _, err := t.tx.ExecContext(ctx, "SAVEPOINT zw_write"); err != nil {
		return err
	}
	if err := fn(); err != nil {
		_, rerr := t.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT zw_write")
		return errors.Join(err, rerr)
	}
	_, err := t.tx.ExecContext(ctx, "RELEASE SAVEPOINT zw_write")
	return err
}

// del runs a :execrows delete and reports ErrNotFound when no row matched.
func (s *Store) del(ctx context.Context, op string, fn func(q *sqlcgen.Queries) (int64, error)) error {
	return s.write(ctx, op, true, func(q *sqlcgen.Queries) error {
		n, err := fn(q)
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// now returns the clock time, UTC, at the millisecond resolution of storage.
func (s *Store) now() time.Time {
	return s.c.clock().UTC().Truncate(time.Millisecond)
}
