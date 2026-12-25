// Package postgres is the PostgreSQL (pgx) implementation of store.Store, for
// deployments where several gateway processes share one database.
//
// The queries and the store logic are sqlstore's. This package adds the
// connection, the write lock and the LISTEN/NOTIFY change feed.
package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/migrations"
	"github.com/zapway/zapway/internal/store/sqlstore"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

const (
	// channel is the NOTIFY channel. A payload is "<schema> <instance>".
	channel = "zapway_changes"
	// Advisory lock classes. The second key is the schema, so installations in
	// different schemas of one database do not block each other.
	lockWrites  = 0x7a770001
	lockMigrate = 0x7a770002

	maxConns       = 10
	connectTimeout = 10 * time.Second
	// idleTxTimeout frees the write lock if a process stops inside a
	// transaction without dropping its connection.
	idleTxTimeout = "60000" // ms

	defaultPingEvery = 30 * time.Second
	pingTimeout      = 5 * time.Second
	retryMin         = time.Second
	retryMax         = 30 * time.Second
)

// Options configures Open.
type Options struct {
	// DSN is a postgres:// URL or a keyword/value string. It may hold a
	// password and is never logged or put in an error.
	DSN string
	// Clock supplies timestamps. Default time.Now; tests inject a fake.
	Clock func() time.Time
	// Logger receives migration progress and listener failures. Default
	// discards.
	Logger *slog.Logger

	pingEvery time.Duration // tests only
}

// Store implements store.Store on PostgreSQL.
type Store struct {
	*sqlstore.Store
	db       *sql.DB
	instance string
	schema   string
	log      *slog.Logger

	stop      context.CancelFunc
	stopped   chan struct{}
	closeOnce sync.Once
	closeErr  error
}

var _ store.Store = (*Store)(nil)

// Open connects, applies all pending migrations and starts listening for
// changes made by other processes.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.pingEvery <= 0 {
		opts.pingEvery = defaultPingEvery
	}
	cfg, err := parseDSN(opts.DSN)
	if err != nil {
		return nil, err
	}

	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns / 2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	fail := func(op string, err error) (*Store, error) {
		_ = db.Close()
		return nil, fmt.Errorf("postgres: %s: %w", op, err)
	}

	var schema string
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(current_schema(), '')").Scan(&schema); err != nil {
		return fail("connect", err)
	}
	if err := migrate(ctx, db, opts.Logger); err != nil {
		return fail("migrate", err)
	}

	s := &Store{db: db, instance: rand.Text(), schema: schema, log: opts.Logger, stopped: make(chan struct{})}
	s.Store = sqlstore.New(sqlstore.Options{Write: db, Read: db, Clock: opts.Clock, Dialect: dialect{instance: s.instance}})

	// Listening before Open returns means no write made after it is missed.
	conn, err := listen(ctx, cfg)
	if err != nil {
		return fail("listen", err)
	}
	lctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s.stop = stop
	go s.listenLoop(lctx, cfg, conn, opts.pingEvery)
	return s, nil
}

// parseDSN never returns the driver's error: it can quote the DSN.
func parseDSN(dsn string) (*pgx.ConnConfig, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("postgres: open: empty DSN")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("postgres: open: the DSN cannot be parsed")
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = connectTimeout
	}
	for k, v := range map[string]string{"application_name": "zapway", "idle_in_transaction_session_timeout": idleTxTimeout} {
		if _, ok := cfg.RuntimeParams[k]; !ok {
			cfg.RuntimeParams[k] = v
		}
	}
	return cfg, nil
}

// migrate runs under a session lock, so replicas that start together apply each
// migration once. The lock covers goose's version table too.
func migrate(ctx context.Context, db *sql.DB, log *slog.Logger) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	const key = "$1, hashtext(COALESCE(current_schema(), ''))"
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock("+key+")", lockMigrate); err != nil {
		return err
	}
	defer func() {
		// A lock left on a pooled connection would block the next replica.
		_, uerr := conn.ExecContext(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock("+key+")", lockMigrate)
		err = errors.Join(err, uerr)
	}()
	p, err := newProvider(db)
	if err != nil {
		return err
	}
	return sqlstore.Up(ctx, p, log)
}

// newProvider builds the goose provider over the embedded migrations.
func newProvider(db *sql.DB) (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
}

// SchemaVersion returns the highest applied goose migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied").Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("postgres: schema version: %w", err)
	}
	return v, nil
}

// Close stops the listener and closes the pool and every Changes channel. It
// is idempotent.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		s.stop()
		<-s.stopped
		s.closeErr = s.Store.Close()
	})
	return s.closeErr
}

// listen opens a dedicated connection subscribed to the change channel.
func listen(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, cfg.Copy())
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}

// listenLoop turns notifications from other processes into change signals
// until Close. A lost connection is replaced; whatever was sent meanwhile is
// gone, so a reconnect signals once.
func (s *Store) listenLoop(ctx context.Context, cfg *pgx.ConnConfig, conn *pgx.Conn, pingEvery time.Duration) {
	defer close(s.stopped)
	for {
		err := s.receive(ctx, conn, pingEvery)
		closeConn(conn)
		if ctx.Err() != nil {
			return
		}
		s.log.Warn("postgres change listener lost; reconnecting", "error", err)
		delay := retryMin
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			if conn, err = listen(ctx, cfg); err == nil {
				break
			}
			delay = min(delay*2, retryMax)
			s.log.Warn("postgres change listener reconnect failed", "error", err, "retry_in", delay)
		}
		s.log.Info("postgres change listener reconnected")
		s.Signal()
	}
}

func closeConn(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	_ = conn.Close(ctx)
}

// receive signals until the connection fails or ctx ends. A quiet connection
// is pinged, because a dead one can otherwise look idle for ever.
func (s *Store) receive(ctx context.Context, conn *pgx.Conn, pingEvery time.Duration) error {
	for {
		wctx, cancel := context.WithTimeout(ctx, pingEvery)
		n, err := conn.WaitForNotification(wctx)
		idle := errors.Is(wctx.Err(), context.DeadlineExceeded)
		cancel()
		switch {
		case n != nil:
			// This process signalled its own writes when they committed.
			if n.Payload != s.schema+" "+s.instance && strings.HasPrefix(n.Payload, s.schema+" ") {
				s.Signal()
			}
		case ctx.Err() != nil:
			return ctx.Err()
		case idle && !conn.IsClosed():
			pctx, cancel := context.WithTimeout(ctx, pingTimeout)
			err = conn.Ping(pctx)
			cancel()
			if err != nil {
				return err
			}
		default:
			return err
		}
	}
}

// dialect is PostgreSQL's side of sqlstore.
type dialect struct{ instance string }

func (dialect) Name() string { return "postgres" }

func (dialect) Wrap(db sqlcgen.DBTX) sqlcgen.DBTX { return rebinder{db} }

func (dialect) LockWrites(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1, hashtext(COALESCE(current_schema(), '')))", lockWrites)
	return err
}

// Publish is delivered by Postgres only if tx commits.
func (d dialect) Publish(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_notify($1, COALESCE(current_schema(), '') || ' ' || $2::text)", channel, d.instance)
	return err
}

func (dialect) Classify(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return nil
	}
	switch pe.Code {
	case "23505": // unique_violation
		return store.ErrConflict
	case "23503", "23001": // foreign_key_violation, restrict_violation
		return store.ErrReference
	case "23502", "23514", "22021", "22P05": // not_null, check, bad encoding
		return store.ErrInvalid
	}
	return nil
}

// rebinder rewrites the generated queries' ? and ?N placeholders to $N.
type rebinder struct{ db sqlcgen.DBTX }

var rebound sync.Map // query -> rebound query; the set of queries is fixed

// rebind numbers bare ? placeholders in order and keeps explicit ?N numbers.
// Text inside single quotes and -- comments is left alone.
func rebind(q string) string {
	if v, ok := rebound.Load(q); ok {
		return v.(string)
	}
	var b strings.Builder
	quoted, comment, next := false, false, 0
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case comment:
			comment = c != '\n'
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '-' && i+1 < len(q) && q[i+1] == '-':
			comment = true
		case c == '?':
			j := i + 1
			for j < len(q) && q[j] >= '0' && q[j] <= '9' {
				j++
			}
			n := q[i+1 : j]
			if n == "" {
				next++
				n = strconv.Itoa(next)
			}
			b.WriteByte('$')
			b.WriteString(n)
			i = j - 1
			continue
		}
		b.WriteByte(c)
	}
	out := b.String()
	rebound.Store(q, out)
	return out
}

func (r rebinder) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return r.db.ExecContext(ctx, rebind(q), args...)
}

func (r rebinder) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	return r.db.PrepareContext(ctx, rebind(q))
}

func (r rebinder) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return r.db.QueryContext(ctx, rebind(q), args...)
}

func (r rebinder) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return r.db.QueryRowContext(ctx, rebind(q), args...)
}

// ParseDSN parses a connection string as Open does, for other users of a
// Postgres server such as the request-log sink. Its error never holds the DSN.
func ParseDSN(dsn string) (*pgx.ConnConfig, error) { return parseDSN(dsn) }
