package requestlog_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
	"github.com/zapway/zapway/internal/telemetry"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func open(t *testing.T, dsn string, c *clock) *requestlog.Sink {
	t.Helper()
	s, err := requestlog.Open(t.Context(), requestlog.Options{DSN: dsn, Retention: 48 * time.Hour, Clock: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func event(org, trace string, at time.Time) telemetry.Event {
	return telemetry.Event{
		TraceID: trace, Time: at, Surface: canonical.SurfaceChatCompletions, OrgID: org, KeyID: "k1", UserID: "u1",
		ProviderSlug: "p", Model: "m", Status: 200, Outcome: telemetry.OutcomeOK, Priced: true, CostNanoUSD: 42,
		Usage: canonical.Usage{PromptTokens: 3, CompletionTokens: 1}, Latency: 120 * time.Millisecond,
		Tags: map[string]string{"env": "dev"}, RouteReason: "room",
		Trace: &telemetry.Trace{Request: []byte("req " + trace), Response: []byte("resp " + trace)},
	}
}

func count(t *testing.T, dsn, q string) (n int) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const partitionCount = "SELECT count(*) FROM pg_inherits WHERE inhparent = to_regclass('request_logs')"

func TestSinkWriteListGet(t *testing.T) {
	dsn := pgtest.DSN(t)
	c := &clock{t: time.Date(2026, 12, 25, 23, 0, 0, 0, time.UTC)}
	s := open(t, dsn, c)
	ctx := t.Context()
	now := c.Now()

	batch := []telemetry.Event{event("o1", "a", now.Add(-3*time.Minute)), event("o1", "b", now.Add(-2*time.Minute)),
		event("o1", "c", now.Add(-time.Minute)), event("o2", "other", now)}
	noTrace := event("o1", "untraced", now)
	noTrace.Trace = nil
	batch = append(batch, noTrace)
	// Yesterday has no partition yet: the write creates it.
	batch = append(batch, event("o1", "yesterday", now.Add(-30*time.Hour)))
	// Older than retention: never stored.
	batch = append(batch, event("o1", "ancient", now.Add(-72*time.Hour)))
	if err := s.WriteTraces(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if n := count(t, dsn, "SELECT count(*) FROM request_logs"); n != 5 {
		t.Fatalf("rows = %d, want 5", n)
	}

	var got []string
	f := requestlog.Filter{Limit: 2}
	for {
		page, err := s.List(ctx, "o1", f)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			if r.RequestBody != "" || r.ResponseBody != "" {
				t.Fatal("List returned bodies")
			}
			got = append(got, r.TraceID)
		}
		if page.Next == "" {
			break
		}
		f.Cursor = page.Next
	}
	if fmt.Sprint(got) != "[c b a yesterday]" {
		t.Fatalf("list = %v", got)
	}

	r, err := s.Get(ctx, "o1", "b")
	if err != nil || r.RequestBody != "req b" || r.ResponseBody != "resp b" || r.InputTokens != 3 || r.CostNanoUSD != 42 ||
		r.LatencyMS != 120 || r.Tags["env"] != "dev" || r.RouteReason != "room" || !r.Time.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("get = %+v, %v", r, err)
	}
	if _, err := s.Get(ctx, "o2", "b"); !errors.Is(err, requestlog.ErrNotFound) {
		t.Fatalf("another org's row = %v, want not found", err)
	}
	for name, f := range map[string]requestlog.Filter{
		"trace":  {TraceID: "a"},
		"window": {From: now.Add(-3 * time.Minute), To: now.Add(-2 * time.Minute)},
	} {
		page, err := s.List(ctx, "o1", f)
		if err != nil || len(page.Records) != 1 || page.Records[0].TraceID != "a" {
			t.Errorf("%s filter = %+v, %v", name, page.Records, err)
		}
	}
	for _, bad := range []string{"!!", "bm9wZQ"} {
		if _, err := s.List(ctx, "o1", requestlog.Filter{Cursor: bad}); !errors.Is(err, requestlog.ErrBadCursor) {
			t.Errorf("cursor %q = %v", bad, err)
		}
	}
}

func TestSinkExpiresWholeDays(t *testing.T) {
	dsn := pgtest.DSN(t)
	c := &clock{t: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	s := open(t, dsn, c)
	ctx := t.Context()
	if err := s.WriteTraces(ctx, []telemetry.Event{event("o1", "old", c.Now())}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, dsn, partitionCount); n != 2 {
		t.Fatalf("partitions = %d, want today and tomorrow", n)
	}

	// Past retention but the day is not over it yet: hidden, not yet dropped.
	c.add(49 * time.Hour)
	if _, err := s.Get(ctx, "o1", "old"); !errors.Is(err, requestlog.ErrNotFound) {
		t.Fatalf("expired row was served: %v", err)
	}
	if page, err := s.List(ctx, "o1", requestlog.Filter{}); err != nil || len(page.Records) != 0 {
		t.Fatalf("expired rows were listed: %+v %v", page.Records, err)
	}
	c.add(24 * time.Hour)
	if err := s.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, dsn, "SELECT count(*) FROM request_logs"); n != 0 {
		t.Fatalf("rows after expiry = %d", n)
	}
	// 25th dropped; 26th (tomorrow at first), 28th and 29th remain.
	if n := count(t, dsn, "SELECT count(*) FROM pg_class WHERE relname = 'request_logs_p20261225' AND relnamespace = current_schema()::regnamespace"); n != 0 {
		t.Fatal("the expired partition still exists")
	}
}

// Several replicas start and maintain at once.
func TestSinkReplicas(t *testing.T) {
	dsn := pgtest.DSN(t)
	c := &clock{t: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			s, err := requestlog.Open(context.Background(), requestlog.Options{DSN: dsn, Clock: c.Now})
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = s.Close() }()
			if err := s.Maintain(context.Background()); err != nil {
				t.Error(err)
			}
			if err := s.WriteTraces(context.Background(), []telemetry.Event{event("o1", fmt.Sprint(i), c.Now().Add(-30*time.Hour))}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := count(t, dsn, "SELECT count(*) FROM request_logs"); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}
	if n := count(t, dsn, "SELECT max(version_id) FROM goose_request_logs_version"); n != 2 {
		t.Fatalf("schema version = %d", n)
	}
}

func TestSinkCleansTextAndNeverQuotesIt(t *testing.T) {
	dsn := pgtest.DSN(t)
	c := &clock{t: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	s := open(t, dsn, c)
	e := event("o1", "bad", c.Now())
	e.Model, e.Tags = "m\x00\xff", map[string]string{"k\x00": "v\x00\xfe"}
	e.Trace = &telemetry.Trace{Request: []byte("a\x00b\xffc"), Response: []byte("ok")}
	if err := s.WriteTraces(t.Context(), []telemetry.Event{e}); err != nil {
		t.Fatal(err)
	}
	r, err := s.Get(t.Context(), "o1", "bad")
	if err != nil || r.RequestBody != "ab\uFFFDc" || r.Model != "m\uFFFD" || r.Tags["k"] != "v\uFFFD" {
		t.Fatalf("= %q %q %v %v", r.RequestBody, r.Model, r.Tags, err)
	}

	// A write the server refuses reports a code, not the value.
	e = event("o1", "secretvalue", c.Now())
	e.Status = 1 << 40
	err = s.WriteTraces(t.Context(), []telemetry.Event{e})
	if err == nil || strings.Contains(err.Error(), "secretvalue") || strings.Contains(err.Error(), "1099511627776") {
		t.Fatalf("error = %v", err)
	}
}

func TestSinkOpenErrorsHideTheDSN(t *testing.T) {
	for _, dsn := range []string{"postgres://u:hunter2@127.0.0.1:1/db?connect_timeout=1", "postgres://u:hunter2@[", ""} {
		_, err := requestlog.Open(t.Context(), requestlog.Options{DSN: dsn})
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Open(%q) = %v", dsn, err)
		}
	}
}

// A shorter retention says what it would delete, then deletes it.
func TestShorterRetention(t *testing.T) {
	dsn := pgtest.DSN(t)
	c := &clock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	s := open(t, dsn, c)
	if err := s.SetRetention(t.Context(), 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	// One request a day for five days.
	for i := range 5 {
		if err := s.WriteTraces(t.Context(), []telemetry.Event{event("o", fmt.Sprint("t", i), c.Now())}); err != nil {
			t.Fatal(err)
		}
		c.add(24 * time.Hour)
	}
	c.add(-24 * time.Hour) // now is the fifth day
	got, err := s.Preview(t.Context(), 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Days 1 and 2 are older than two days as a whole.
	if got.Days != 2 || got.Rows != 2 || got.OldestKept.Format(time.DateOnly) != "2026-03-03" {
		t.Fatalf("preview = %+v", got)
	}
	if n := count(t, dsn, "SELECT count(*) FROM request_logs"); n != 5 {
		t.Fatalf("preview deleted: %d rows", n)
	}
	if err := s.SetRetention(t.Context(), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if n := count(t, dsn, "SELECT count(*) FROM request_logs"); n != 3 {
		t.Fatalf("%d rows left, want 3", n)
	}
}
