// Package requestlog is the Postgres request log: the only place request and
// response bodies are persisted, and only for requests whose policy allows it.
//
// The sink is written by the telemetry pipeline, never by a request. It has its
// own connection string, so it can sit beside a SQLite config store. Rows are
// partitioned by UTC day and whole days are dropped once they are older than
// the retention period.
package requestlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/zapway/zapway/internal/store/postgres"
	"github.com/zapway/zapway/internal/telemetry"
)

const (
	// DefaultRetention is how long a row is kept unless configured.
	DefaultRetention = 7 * 24 * time.Hour

	day             = 24 * time.Hour
	partitionPrefix = "request_logs_p"
	dayLayout       = "20060102"
	maxConns        = 4
	insertRows      = 50
	maintainEvery   = time.Hour
	maintainTimeout = time.Minute
)

// Options configures Open.
type Options struct {
	// DSN is a postgres:// URL or keyword/value string. It may hold a password
	// and is never logged or put in an error.
	DSN string
	// Retention is how long rows are kept. Default DefaultRetention.
	Retention time.Duration
	// Logger receives migration and maintenance messages. Default discards.
	Logger *slog.Logger
	// Clock supplies the current time. Default time.Now.
	Clock func() time.Time
}

// Sink writes and reads the request log. It is safe for concurrent use.
type Sink struct {
	db        *sql.DB
	retention atomic.Int64 // a time.Duration
	log       *slog.Logger
	now       func() time.Time

	mu   sync.Mutex
	days map[string]bool // partitions known to exist, by dayLayout

	stop      context.CancelFunc
	stopped   chan struct{}
	closeOnce sync.Once
	closeErr  error
}

var _ telemetry.TraceWriter = (*Sink)(nil)

// Open connects, applies the sink's migrations, creates the current partitions,
// drops expired ones and starts hourly maintenance.
func Open(ctx context.Context, o Options) (*Sink, error) {
	if o.Retention <= 0 {
		o.Retention = DefaultRetention
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Clock == nil {
		o.Clock = time.Now
	}
	cfg, err := postgres.ParseDSN(o.DSN)
	if err != nil {
		return nil, fmt.Errorf("requestlog: %w", err)
	}
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns / 2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	s := &Sink{db: db, log: o.Logger, now: o.Clock, days: map[string]bool{}, stopped: make(chan struct{})}
	s.retention.Store(int64(o.Retention))
	if err := migrate(ctx, db, o.Logger); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("requestlog: migrate: %w", err)
	}
	if err := s.Maintain(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	mctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s.stop = stop
	go s.loop(mctx)
	return s, nil
}

// Close stops maintenance and closes the pool. It is idempotent.
func (s *Sink) Close() error {
	s.closeOnce.Do(func() {
		s.stop()
		<-s.stopped
		s.closeErr = s.db.Close()
	})
	return s.closeErr
}

func (s *Sink) loop(ctx context.Context) {
	defer close(s.stopped)
	t := time.NewTicker(maintainEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			mctx, cancel := context.WithTimeout(ctx, maintainTimeout)
			if err := s.Maintain(mctx); err != nil {
				s.log.Warn("request log maintenance failed", "error", err)
			}
			cancel()
		}
	}
}

// cutoff is the oldest request time still kept.
func (s *Sink) cutoff() time.Time { return s.now().UTC().Add(-s.Retention()) }

// Retention is how long rows are kept.
func (s *Sink) Retention() time.Duration { return time.Duration(s.retention.Load()) }

// SetRetention changes how long rows are kept and, when that is a change,
// drops what is now expired.
func (s *Sink) SetRetention(ctx context.Context, d time.Duration) error {
	if d <= 0 || time.Duration(s.retention.Swap(int64(d))) == d {
		return nil
	}
	return s.Maintain(ctx)
}

// Removal is what keeping the request log for less time would delete.
type Removal struct {
	Days int   // whole days
	Rows int64 // requests
	// OldestKept is the first day that would stay.
	OldestKept time.Time
}

// Preview says what a retention of d would delete now.
func (s *Sink) Preview(ctx context.Context, d time.Duration) (Removal, error) {
	// A day goes once all of it is older than the retention.
	first := s.now().UTC().Add(-d).Truncate(day)
	out := Removal{OldestKept: s.now().UTC().Truncate(day)}
	err := s.ddl(ctx, "preview retention", func(tx *sql.Tx) error {
		names, err := partitions(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range names {
			on, err := time.Parse(dayLayout, strings.TrimPrefix(name, partitionPrefix))
			switch {
			case err != nil:
			case on.Before(first):
				out.Days++
			case on.Before(out.OldestKept):
				out.OldestKept = on
			}
		}
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM request_logs WHERE ts < $1", first).Scan(&out.Rows)
	})
	return out, err
}

// Maintain creates today's and tomorrow's partitions and drops every partition
// whose whole day is older than the retention period. It runs on Open and
// hourly; replicas are serialised by an advisory lock.
func (s *Sink) Maintain(ctx context.Context) error {
	today := s.now().UTC().Truncate(day)
	cutoff := s.cutoff()
	return s.ddl(ctx, "maintain partitions", func(tx *sql.Tx) error {
		for _, d := range []time.Time{today, today.Add(day)} {
			if err := createPartition(ctx, tx, d); err != nil {
				return err
			}
		}
		names, err := partitions(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range names {
			d, err := time.Parse(dayLayout, strings.TrimPrefix(name, partitionPrefix))
			if err != nil || d.Add(day).After(cutoff) {
				continue
			}
			// The name is partitionPrefix and eight digits, checked above.
			if _, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS "+partitionPrefix+d.Format(dayLayout)); err != nil {
				return err
			}
			delete(s.days, d.Format(dayLayout))
			s.log.Info("request log partition dropped", "day", d.Format(time.DateOnly))
		}
		s.days[today.Format(dayLayout)] = true
		s.days[today.Add(day).Format(dayLayout)] = true
		return nil
	})
}

// ddl runs f in a transaction holding the partition lock. It holds s.mu, so f
// may change s.days.
func (s *Sink) ddl(ctx context.Context, op string, f func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		// A DROP waits for readers; give up and retry later rather than queue
		// every insert behind it.
		if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout = '10s'"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1, "+schemaKey+")", lockPartitions); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		clear(s.days) // nothing done in the transaction can be relied on
		return fmt.Errorf("requestlog: %s: %w", op, safe(err))
	}
	return nil
}

func createPartition(ctx context.Context, tx *sql.Tx, d time.Time) error {
	// Partition bounds cannot be parameters; both values are formatted dates.
	_, err := tx.ExecContext(ctx, fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s%s PARTITION OF request_logs FOR VALUES FROM ('%s 00:00:00+00') TO ('%s 00:00:00+00')",
		partitionPrefix, d.Format(dayLayout), d.Format(time.DateOnly), d.Add(day).Format(time.DateOnly)))
	return err
}

// partitions lists the partitions of request_logs in this schema.
func partitions(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = to_regclass('request_logs') ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// safe keeps only what cannot quote a value that was being written: a server
// error's message and the driver's encoding errors both can.
func safe(err error) error {
	var pe *pgconn.PgError
	var ne net.Error
	switch {
	case errors.As(err, &pe):
		return fmt.Errorf("postgres error, SQLSTATE %s", pe.Code)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne):
		return err
	}
	return errors.New("database driver error")
}

// cleanText drops NUL and replaces invalid UTF-8, which Postgres refuses.
func cleanText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

func cleanTags(tags map[string]string) string {
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		out[cleanText(k)] = cleanText(v)
	}
	b, _ := json.Marshal(out) // a map of strings always marshals
	return string(b)
}

const columns = `ts, org_id, trace_id, surface, key_id, user_id, team_id, provider, model, stream,
	status, outcome, error_kind, input_tokens, output_tokens, cost_nanousd, priced, latency_ms, ttfb_ms,
	attempts, fallbacks, tags, route_reason`

const insertColumns = 25 // columns plus the two bodies

// WriteTraces implements telemetry.TraceWriter. Events without a Trace, and
// events already older than the retention period, are skipped.
func (s *Sink) WriteTraces(ctx context.Context, batch []telemetry.Event) error {
	cutoff := s.cutoff()
	rows := make([][]any, 0, len(batch))
	days := map[string]time.Time{}
	for _, e := range batch {
		ts := e.Time.UTC()
		if e.Trace == nil || ts.Before(cutoff) {
			continue
		}
		d := ts.Truncate(day)
		days[d.Format(dayLayout)] = d
		rows = append(rows, []any{ts, cleanText(e.OrgID), cleanText(e.TraceID), string(e.Surface),
			cleanText(e.KeyID), cleanText(e.UserID), cleanText(e.TeamID), cleanText(e.ProviderSlug), cleanText(e.Model), e.Stream,
			e.Status, string(e.Outcome), cleanText(e.ErrorKind), e.Usage.PromptTokens, e.Usage.CompletionTokens,
			e.CostNanoUSD, e.Priced, e.Latency.Milliseconds(), e.TTFB.Milliseconds(), e.Attempts, e.Fallbacks,
			cleanTags(e.Tags), cleanText(e.RouteReason), cleanText(string(e.Trace.Request)), cleanText(string(e.Trace.Response))})
	}
	if len(rows) == 0 {
		return nil
	}
	if err := s.ensureDays(ctx, days); err != nil {
		return err
	}
	// One transaction, so a failed batch is dropped whole and never half kept.
	err := func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for len(rows) > 0 {
			n := min(len(rows), insertRows)
			q, args := insertSQL(rows[:n])
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
			rows = rows[n:]
		}
		return tx.Commit()
	}()
	if err != nil {
		s.mu.Lock()
		clear(s.days) // a partition may be gone
		s.mu.Unlock()
		return fmt.Errorf("requestlog: write: %w", safe(err))
	}
	return nil
}

func insertSQL(rows [][]any) (string, []any) {
	var q strings.Builder
	q.WriteString("INSERT INTO request_logs (" + columns + ", request_body, response_body) VALUES ")
	args := make([]any, 0, len(rows)*insertColumns)
	for i, r := range rows {
		if i > 0 {
			q.WriteByte(',')
		}
		q.WriteByte('(')
		for j, v := range r {
			if j > 0 {
				q.WriteByte(',')
			}
			args = append(args, v)
			q.WriteString("$" + strconv.Itoa(len(args)))
		}
		q.WriteByte(')')
	}
	return q.String(), args
}

// ensureDays creates the partitions a batch needs.
func (s *Sink) ensureDays(ctx context.Context, days map[string]time.Time) error {
	s.mu.Lock()
	for k := range days {
		if s.days[k] {
			delete(days, k)
		}
	}
	s.mu.Unlock()
	if len(days) == 0 {
		return nil
	}
	return s.ddl(ctx, "create partition", func(tx *sql.Tx) error {
		for k, d := range days {
			if err := createPartition(ctx, tx, d); err != nil {
				return err
			}
			s.days[k] = true
		}
		return nil
	})
}
