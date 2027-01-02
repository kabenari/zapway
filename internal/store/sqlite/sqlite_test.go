package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/migrations"
	"github.com/zapway/zapway/internal/store/storetest"
)

var testEpoch = time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), Options{Path: path, Clock: func() time.Time { return testEpoch }})
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func openTemp(t *testing.T) *Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "gw.db"))
}

func newSQLiteStore(t *testing.T, clock func() time.Time) store.Store {
	t.Helper()
	s, err := Open(t.Context(), Options{Path: filepath.Join(t.TempDir(), "gw.db"), Clock: clock})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStoreSuite(t *testing.T) {
	storetest.Run(t, newSQLiteStore)
}

var coreTables = []string{
	"alert_channels", "alert_events", "alert_deliveries",
	"request_type_settings", "request_type_spend", "request_labels", "route_picks",
	"orgs", "users", "teams", "team_members", "sso_connections", "virtual_keys", "providers",
	"provider_credentials", "models", "aliases", "configs", "policies", "budgets",
	"usage_rollups", "audit_events", "settings", "service_accounts", "response_affinity",
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func TestMigrationsApplyToFreshDB(t *testing.T) {
	s := openTemp(t)
	v, err := s.SchemaVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if v != 53 {
		t.Fatalf("SchemaVersion = %d, want 53", v)
	}
	for _, name := range coreTables {
		if !tableExists(t, s.c.rdb, name) {
			t.Errorf("table %s does not exist", name)
		}
	}
	// Owned by later work items.
	for _, name := range []string{"request_logs", "request_attempts"} {
		if tableExists(t, s.c.rdb, name) {
			t.Errorf("table %s exists but belongs to a later work item", name)
		}
	}
}

func TestMigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gw.db")
	first, err := Open(t.Context(), Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := openAt(t, path)
	v, err := second.SchemaVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if v != 53 {
		t.Fatalf("SchemaVersion after reopen = %d, want 53", v)
	}
}

func TestMigrationsDownThenUp(t *testing.T) {
	ctx := t.Context()
	abs := filepath.Join(t.TempDir(), "scratch.db")
	db, err := openDB(abs, defaultBusyTimeout, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	p, err := newProvider(db)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("first Up: %v", err)
	}
	for _, name := range coreTables {
		if !tableExists(t, db, name) {
			t.Fatalf("table %s missing after Up", name)
		}
	}
	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("DownTo(0): %v", err)
	}
	for _, name := range coreTables {
		if tableExists(t, db, name) {
			t.Errorf("table %s still exists after DownTo(0)", name)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("second Up: %v", err)
	}
	for _, name := range coreTables {
		if !tableExists(t, db, name) {
			t.Errorf("table %s missing after Down then Up", name)
		}
	}
}

// TestMigrationsPortableSQL guards the promise that the migrations run on
// Postgres too (WI-28): no SQLite-only constructs.
func TestMigrationsPortableSQL(t *testing.T) {
	forbidden := []string{"AUTOINCREMENT", "PRAGMA", " BLOB", "WITHOUT ROWID", "STRICT"}
	var files int
	err := fs.WalkDir(migrations.FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".sql") {
			return err
		}
		files++
		body, err := fs.ReadFile(migrations.FS, path)
		if err != nil {
			return err
		}
		upper := strings.ToUpper(string(body))
		for _, word := range forbidden {
			if strings.Contains(upper, word) {
				t.Errorf("%s contains SQLite-only construct %q", path, strings.TrimSpace(word))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files != 30 {
		t.Errorf("found %d migration files, want 30", files)
	}
}

func pragma(t *testing.T, c *sql.Conn, name string) string {
	t.Helper()
	var v string
	if err := c.QueryRowContext(t.Context(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func TestOpenSetsPragmas(t *testing.T) {
	s := openTemp(t)
	ctx := t.Context()

	// Hold several connections at once so the reader pool has to open fresh
	// ones: the pragmas must apply to each, not just the first.
	var conns []*sql.Conn
	for range 4 {
		c, err := s.c.rdb.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		conns = append(conns, c)
	}
	for i, c := range conns {
		if got := pragma(t, c, "journal_mode"); got != "wal" {
			t.Errorf("reader %d journal_mode = %q, want wal", i, got)
		}
		if got := pragma(t, c, "foreign_keys"); got != "1" {
			t.Errorf("reader %d foreign_keys = %q, want 1", i, got)
		}
		if got := pragma(t, c, "query_only"); got != "1" {
			t.Errorf("reader %d query_only = %q, want 1", i, got)
		}
	}

	w, err := s.c.wdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if got := pragma(t, w, "journal_mode"); got != "wal" {
		t.Errorf("writer journal_mode = %q, want wal", got)
	}
	if got := pragma(t, w, "foreign_keys"); got != "1" {
		t.Errorf("writer foreign_keys = %q, want 1", got)
	}
	if got := pragma(t, w, "query_only"); got != "0" {
		t.Errorf("writer query_only = %q, want 0", got)
	}
}

func TestReaderPoolRejectsWrites(t *testing.T) {
	s := openTemp(t)
	_, err := s.c.rdb.ExecContext(t.Context(), "INSERT INTO settings (key, value, updated_at) VALUES ('k', 'v', 0)")
	if err == nil {
		t.Fatal("write through the reader pool succeeded, want an error")
	}
}

func TestOpenPath(t *testing.T) {
	tests := []struct {
		name string
		path func(t *testing.T) string
		fail bool
	}{
		{"path with a space", func(t *testing.T) string { return filepath.Join(t.TempDir(), "my dir", "gw.db") }, false},
		{"path with a question mark and hash", func(t *testing.T) string { return filepath.Join(t.TempDir(), "a?b#c", "gw.db") }, false},
		{"nested directory that does not exist yet", func(t *testing.T) string { return filepath.Join(t.TempDir(), "a", "b", "c", "gw.db") }, false},
		{"relative path", func(t *testing.T) string { t.Chdir(t.TempDir()); return "rel.db" }, false},
		{"directory under a regular file", func(t *testing.T) string {
			dir := t.TempDir()
			file := filepath.Join(dir, "plain")
			if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(file, "sub", "gw.db")
		}, true},
		{"empty path", func(*testing.T) string { return "" }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := tt.path(t)
			s, err := Open(t.Context(), Options{Path: path})
			if tt.fail {
				if err == nil {
					_ = s.Close()
					t.Fatalf("Open(%q) succeeded, want an error", path)
				}
				if path != "" && !strings.Contains(err.Error(), path) {
					t.Errorf("error %q does not name the path %q", err, path)
				}
				return
			}
			if err != nil {
				t.Fatalf("Open(%q): %v", path, err)
			}
			defer func() { _ = s.Close() }()
			if _, err := s.CreateOrg(t.Context(), store.Org{Slug: "acme", Name: "Acme"}); err != nil {
				t.Fatalf("CreateOrg: %v", err)
			}
		})
	}
}

func TestOpenRejectsFutureSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gw.db")
	s, err := Open(t.Context(), Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.c.wdb.ExecContext(t.Context(), "INSERT INTO goose_db_version (version_id, is_applied) VALUES (99, 1)"); err != nil {
		t.Fatal(err)
	}
	snapshot := func() (versions, objects int) {
		for q, dst := range map[string]*int{
			"SELECT COUNT(*) FROM goose_db_version": &versions,
			"SELECT COUNT(*) FROM sqlite_master":    &objects,
		} {
			if err := s.c.rdb.QueryRowContext(t.Context(), q).Scan(dst); err != nil {
				t.Fatal(err)
			}
		}
		return versions, objects
	}
	versionsBefore, objectsBefore := snapshot()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = Open(t.Context(), Options{Path: path})
	if err == nil {
		t.Fatal("Open on a newer schema succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "newer") {
		t.Errorf("error %q does not say the schema is newer", err)
	}

	// The failed Open left the database as it was.
	db, err := openDB(path, defaultBusyTimeout, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var versions, objects int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM goose_db_version").Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master").Scan(&objects); err != nil {
		t.Fatal(err)
	}
	if versions != versionsBefore || objects != objectsBefore {
		t.Errorf("database changed: goose rows %d→%d, schema objects %d→%d", versionsBefore, versions, objectsBefore, objects)
	}
}

func TestPingAndClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gw.db")
	s, err := Open(t.Context(), Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Ping(t.Context()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := s.Ping(t.Context()); err == nil {
		t.Fatal("Ping after Close succeeded, want an error")
	}
}

func TestConcurrentWritersNoBusy(t *testing.T) {
	s := openTemp(t)
	ctx := t.Context()
	org, err := s.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}

	const writers, each = 8, 50
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for g := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				_, err := s.CreateConfig(ctx, store.Config{OrgID: org.ID, Name: fmt.Sprintf("cfg-%d-%d", g, i)})
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("%d writes failed, first: %v", len(errs), errs[0])
	}
	cfgs, err := s.ListConfigs(ctx, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfgs) != writers*each {
		t.Fatalf("ListConfigs = %d rows, want %d", len(cfgs), writers*each)
	}
}

func TestReadersDuringWrites(t *testing.T) {
	s := openTemp(t)
	ctx := t.Context()
	org, err := s.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	readerErrs := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			last := 0
			for {
				cfgs, err := s.ListConfigs(ctx, org.ID)
				if err != nil {
					readerErrs <- err
					return
				}
				if len(cfgs) < last {
					readerErrs <- fmt.Errorf("row count went backwards: %d then %d", last, len(cfgs))
					return
				}
				last = len(cfgs)
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}

	var writeErr error
	for i := range 100 {
		if _, writeErr = s.CreateConfig(ctx, store.Config{OrgID: org.ID, Name: fmt.Sprintf("cfg-%d", i)}); writeErr != nil {
			break
		}
	}
	close(done)
	wg.Wait()
	close(readerErrs)
	if writeErr != nil {
		t.Fatalf("write: %v", writeErr)
	}
	for err := range readerErrs {
		t.Errorf("reader: %v", err)
	}
}

// pending reports whether a signal is waiting, without blocking. Signals are
// sent before a write returns, so the answer is deterministic.
func pending(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func newOrg(t *testing.T, s store.Store, slug string) store.Org {
	t.Helper()
	o, err := s.CreateOrg(t.Context(), store.Org{Slug: slug, Name: slug})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestChangesSignalsOncePerCommit(t *testing.T) {
	s := openTemp(t)
	ch := s.Changes(t.Context())

	newOrg(t, s, "one")
	if !pending(ch) {
		t.Fatal("a config write produced no signal")
	}
	if pending(ch) {
		t.Fatal("one write produced more than one signal")
	}

	// A burst with nobody reading coalesces into one pending signal.
	for _, slug := range []string{"a", "b", "c", "d", "e"} {
		newOrg(t, s, slug)
	}
	if !pending(ch) {
		t.Fatal("burst produced no signal")
	}
	if pending(ch) {
		t.Fatal("burst produced more than one pending signal")
	}
}

func TestChangesFansOutToEverySubscriber(t *testing.T) {
	s := openTemp(t)
	a, b := s.Changes(t.Context()), s.Changes(t.Context())
	newOrg(t, s, "one")
	if !pending(a) || !pending(b) {
		t.Fatal("not every subscriber got the signal")
	}
}

func TestChangesNotSignalledForUsageAuditSettings(t *testing.T) {
	s := openTemp(t)
	ctx := t.Context()
	org := newOrg(t, s, "acme")
	user, err := s.CreateUser(ctx, store.User{OrgID: org.ID, Email: "a@example.com", Role: store.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	ch := s.Changes(ctx)

	writes := map[string]func() error{
		"usage rollups": func() error {
			return s.UpsertUsageRollups(ctx, []store.UsageRollup{{Granularity: store.GranularityMinute, BucketStart: testEpoch, Requests: 1}})
		},
		"audit event": func() error {
			_, err := s.AppendAuditEvent(ctx, store.AuditEvent{Action: "x"})
			return err
		},
		"setting":    func() error { return s.SetSetting(ctx, "k", "v") },
		"user login": func() error { return s.TouchUserLogin(ctx, user.ID, testEpoch) },
	}
	for name, write := range writes {
		if err := write(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if pending(ch) {
			t.Errorf("%s write produced a change signal", name)
		}
	}
}

func TestChangesNotSignalledOnFailedWrite(t *testing.T) {
	s := openTemp(t)
	ch := s.Changes(t.Context())
	if _, err := s.CreateOrg(t.Context(), store.Org{Slug: "Bad/Slug", Name: "x"}); err == nil {
		t.Fatal("expected a validation error")
	}
	if _, err := s.CreateUser(t.Context(), store.User{OrgID: "org_missing", Email: "a@example.com", Role: store.RoleAdmin}); err == nil {
		t.Fatal("expected a foreign key error")
	}
	if pending(ch) {
		t.Fatal("a failed write produced a change signal")
	}
}

func TestChangesClosedOnContextCancel(t *testing.T) {
	s := openTemp(t)
	ctx, cancel := context.WithCancel(t.Context())
	ch := s.Changes(ctx)
	cancel()
	for range ch { // returns once the channel is closed
	}
	// A later write neither panics nor blocks on the closed subscriber.
	newOrg(t, s, "after-cancel")
}

func TestChangesClosedWhenContextAlreadyDone(t *testing.T) {
	s := openTemp(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range s.Changes(ctx) {
	}
}

func TestChangesClosedOnStoreClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gw.db")
	s, err := Open(t.Context(), Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ch := s.Changes(t.Context())
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	for range s.Changes(t.Context()) { // subscribing after Close yields a closed channel
	}
}

func TestInTxRollbackEmitsNoSignal(t *testing.T) {
	s := openTemp(t)
	ch := s.Changes(t.Context())
	boom := errors.New("boom")
	err := s.InTx(t.Context(), func(tx store.Store) error {
		newOrg(t, tx, "one")
		newOrg(t, tx, "two")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx = %v, want boom", err)
	}
	if pending(ch) {
		t.Fatal("a rolled-back transaction produced a change signal")
	}
	orgs, err := s.ListOrgs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(orgs) != 0 {
		t.Fatalf("rolled-back transaction left %d orgs", len(orgs))
	}
}

func TestInTxCommitEmitsOneSignal(t *testing.T) {
	s := openTemp(t)
	ch := s.Changes(t.Context())
	err := s.InTx(t.Context(), func(tx store.Store) error {
		newOrg(t, tx, "one")
		newOrg(t, tx, "two")
		newOrg(t, tx, "three")
		if pending(ch) {
			t.Error("signal fired before the commit")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !pending(ch) {
		t.Fatal("committed transaction produced no signal")
	}
	if pending(ch) {
		t.Fatal("committed transaction produced more than one signal")
	}
}

func TestInTxWithoutConfigWritesEmitsNoSignal(t *testing.T) {
	s := openTemp(t)
	ch := s.Changes(t.Context())
	err := s.InTx(t.Context(), func(tx store.Store) error {
		return tx.SetSetting(t.Context(), "k", "v")
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending(ch) {
		t.Fatal("a settings-only transaction produced a change signal")
	}
}
