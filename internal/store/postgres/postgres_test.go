package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
	"github.com/zapway/zapway/internal/store/storetest"
)

// wait is how long a test allows for a notification to cross the server.
const wait = 10 * time.Second

func open(t *testing.T, opts Options) *Store {
	t.Helper()
	s, err := Open(t.Context(), opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStoreSuite(t *testing.T) {
	storetest.Run(t, func(t *testing.T, clock func() time.Time) store.Store {
		t.Helper()
		return open(t, Options{DSN: pgtest.DSN(t), Clock: clock})
	})
}

// signalled reports whether a signal arrives in time. Zero only looks: a
// select against an expired timer could pick the timer over a pending signal.
func signalled(ch <-chan struct{}, within time.Duration) bool {
	if within == 0 {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	select {
	case <-ch:
		return true
	case <-time.After(within):
		return false
	}
}

func TestChangesCrossProcesses(t *testing.T) {
	dsn := pgtest.DSN(t)
	a, b := open(t, Options{DSN: dsn}), open(t, Options{DSN: dsn})
	other := open(t, Options{DSN: pgtest.DSN(t)}) // same database, another schema
	chA, chB, chOther := a.Changes(t.Context()), b.Changes(t.Context()), other.Changes(t.Context())

	org, err := a.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	if !signalled(chA, 0) {
		t.Error("the writer was not signalled before the write returned")
	}
	if !signalled(chB, wait) {
		t.Fatal("the other store got no signal")
	}
	if signalled(chA, 500*time.Millisecond) {
		t.Error("the writer was signalled twice for its own write")
	}
	if signalled(chOther, 0) {
		t.Error("a store on another schema was signalled")
	}

	// Writes that are not config, and rolled-back ones, tell nobody.
	if err := a.SetSetting(t.Context(), "k", "v"); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err = a.InTx(t.Context(), func(tx store.Store) error {
		if _, err := tx.CreateTeam(t.Context(), store.Team{OrgID: org.ID, Slug: "core"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx = %v", err)
	}
	if signalled(chB, 500*time.Millisecond) {
		t.Error("signalled for a settings write or a rollback")
	}
}

func TestListenerReconnects(t *testing.T) {
	dsn := pgtest.DSN(t)
	a := open(t, Options{DSN: dsn})
	b := open(t, Options{DSN: dsn})
	ch := b.Changes(t.Context())

	// Terminate every other zapway listener of this schema's database. Only
	// connections whose last statement was LISTEN are listeners.
	var n int
	err := a.db.QueryRowContext(t.Context(), `SELECT count(*) FILTER (WHERE pg_terminate_backend(pid))
		FROM pg_stat_activity WHERE query = 'LISTEN `+channel+`' AND datname = current_database()`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("terminated %d listeners, want at least 2", n)
	}
	if !signalled(ch, wait) {
		t.Fatal("no signal after the reconnect")
	}
	if _, err := a.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"}); err != nil {
		t.Fatal(err)
	}
	if !signalled(ch, wait) {
		t.Fatal("the reconnected listener got no notification")
	}
}

func TestIdleListenerStaysUsable(t *testing.T) {
	dsn := pgtest.DSN(t)
	a := open(t, Options{DSN: dsn})
	b := open(t, Options{DSN: dsn, pingEvery: 20 * time.Millisecond})
	ch := b.Changes(t.Context())
	// Several idle deadlines and pings must leave the connection listening.
	// A reconnect would also signal, so none may be pending.
	if signalled(ch, 300*time.Millisecond) {
		t.Fatal("an idle listener signalled: it reconnected")
	}
	if _, err := a.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"}); err != nil {
		t.Fatal(err)
	}
	if !signalled(ch, wait) {
		t.Fatal("no notification after idle pings")
	}
}

func TestConcurrentOpenMigratesOnce(t *testing.T) {
	dsn := pgtest.DSN(t)
	const n = 4
	var wg sync.WaitGroup
	stores := make([]*Store, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stores[i], errs[i] = Open(t.Context(), Options{DSN: dsn})
		}()
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("Open %d: %v", i, errs[i])
		}
		defer func() { _ = stores[i].Close() }()
	}
	var applied, distinct int
	if err := stores[0].db.QueryRowContext(t.Context(),
		"SELECT count(*), count(DISTINCT version_id) FROM goose_db_version WHERE version_id > 0").Scan(&applied, &distinct); err != nil {
		t.Fatal(err)
	}
	if applied != 22 || distinct != 22 {
		t.Fatalf("goose rows = %d (%d distinct), want 22 and 22", applied, distinct)
	}
	if v, err := stores[0].SchemaVersion(t.Context()); err != nil || v != 30 {
		t.Fatalf("SchemaVersion = %d, %v, want 30", v, err)
	}
}

func TestMigrationsDownThenUp(t *testing.T) {
	s := open(t, Options{DSN: pgtest.DSN(t)})
	p, err := newProvider(s.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(t.Context(), 0); err != nil {
		t.Fatalf("DownTo(0): %v", err)
	}
	if _, err := s.ListOrgs(t.Context()); err == nil {
		t.Fatal("orgs still readable after DownTo(0)")
	}
	if _, err := p.Up(t.Context()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if _, err := s.ListOrgs(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsFutureSchema(t *testing.T) {
	dsn := pgtest.DSN(t)
	s := open(t, Options{DSN: dsn})
	if _, err := s.db.ExecContext(t.Context(), "INSERT INTO goose_db_version (version_id, is_applied) VALUES (99, TRUE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), Options{DSN: dsn}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("Open = %v, want a newer-schema error", err)
	}
}

// Two replicas flushing the same buckets in opposite order deadlock unless the
// store orders the rows.
func TestConcurrentRollupUpserts(t *testing.T) {
	dsn := pgtest.DSN(t)
	a, b := open(t, Options{DSN: dsn}), open(t, Options{DSN: dsn})
	at := time.Date(2025, 1, 2, 3, 0, 0, 0, time.UTC)
	rows := make([]store.UsageRollup, 100)
	for i := range rows {
		rows[i] = store.UsageRollup{Granularity: store.GranularityMinute, BucketStart: at, KeyID: fmt.Sprintf("key-%03d", i), Requests: 1}
	}
	reversed := slices.Clone(rows)
	slices.Reverse(reversed)

	const rounds = 20
	var wg sync.WaitGroup
	for _, w := range []struct {
		s    *Store
		rows []store.UsageRollup
	}{{a, rows}, {b, reversed}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				if err := w.s.UpsertUsageRollups(context.WithoutCancel(t.Context()), w.rows); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	got, err := a.ListUsageRollups(t.Context(), store.RollupFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(rows) || got[0].Requests != 2*rounds {
		t.Fatalf("rows = %d, requests = %d, want %d and %d", len(got), got[0].Requests, len(rows), 2*rounds)
	}
}

func TestOpenErrorsHideTheDSN(t *testing.T) {
	const password = "s3cret-pw"
	for name, dsn := range map[string]string{
		"unparsable":  "postgres://u:" + password + "@[::1:bad/db",
		"unreachable": "postgres://u:" + password + "@127.0.0.1:1/db?connect_timeout=1",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Open(t.Context(), Options{DSN: dsn})
			if err == nil {
				t.Fatal("Open succeeded")
			}
			if strings.Contains(err.Error(), password) {
				t.Fatalf("error quotes the password: %v", err)
			}
		})
	}
}

func TestRebind(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT * FROM t WHERE a = ? AND b = ?":           "SELECT * FROM t WHERE a = $1 AND b = $2",
		"WHERE (?3 = '' OR a = ?3) LIMIT ?5":              "WHERE ($3 = '' OR a = $3) LIMIT $5",
		"VALUES ('?', ?) -- why?\nON CONFLICT DO NOTHING": "VALUES ('?', $1) -- why?\nON CONFLICT DO NOTHING",
	} {
		if got := rebind(in); got != want {
			t.Errorf("rebind(%q) = %q, want %q", in, got, want)
		}
	}
}
