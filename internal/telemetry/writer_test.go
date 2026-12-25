package telemetry

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestFlushesOnBatchSize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := newFakeStore()
		p := New(fs, Options{BatchSize: 500, FlushInterval: time.Hour})
		p.Start(context.Background())
		for i := range 499 {
			p.Emit(testEvent(fmt.Sprintf("b%d", i%3)))
		}
		synctest.Wait()
		if got := fs.callCount(); got != 0 {
			t.Fatalf("writes after 499 events = %d, want 0", got)
		}
		p.Emit(testEvent("b0"))
		synctest.Wait()
		if got := fs.callCount(); got != 1 {
			t.Fatalf("writes after 500 events = %d, want 1", got)
		}
		if req, _, _ := fs.totals(); req != 500 {
			t.Errorf("requests = %d, want 500", req)
		}
		shutdown(t, p)
	})
}

func TestFlushesOnInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := newFakeStore()
		p := New(fs, Options{}) // default 1s interval
		p.Start(context.Background())
		p.Emit(testEvent("i"))
		time.Sleep(999 * time.Millisecond)
		synctest.Wait()
		if got := fs.callCount(); got != 0 {
			t.Fatalf("writes at 999ms = %d, want 0", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := fs.callCount(); got != 1 {
			t.Fatalf("writes at 1s = %d, want 1", got)
		}
		shutdown(t, p)
	})
}

func TestFlushRetriesWithoutLosingCounters(t *testing.T) {
	fs := newFakeStore()
	fs.failN = 2
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	const n = 25
	for i := range n {
		p.Emit(testEvent(fmt.Sprintf("r%d", i%4)))
	}
	for attempt := 1; attempt <= 3; attempt++ {
		err := p.Flush(t.Context())
		if (err != nil) != (attempt <= 2) {
			t.Fatalf("attempt %d: err = %v", attempt, err)
		}
	}
	req, in, out := fs.totals()
	if req != n || in != 3*n || out != 2*n {
		t.Errorf("totals = %d/%d/%d, want %d/%d/%d (no loss, no double count)", req, in, out, n, 3*n, 2*n)
	}
	if got := p.Stats().FlushErrors; got != 2 {
		t.Errorf("FlushErrors = %d, want 2", got)
	}
}

func TestFlushBackoffCapped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := newFakeStore()
		fs.failAll = true
		p := New(fs, Options{MaxBackoff: 4 * time.Second})
		p.Start(context.Background())
		p.Emit(testEvent("bo"))
		time.Sleep(17 * time.Second)
		synctest.Wait()

		fs.mu.Lock()
		times := append([]time.Duration(nil), fs.times...)
		fs.failAll = false
		fs.mu.Unlock()
		// Failures at 1s, 2s, 4s then every 4s: the delay doubles and stops at the cap.
		want := []time.Duration{1, 2, 4, 8, 12, 16}
		if len(times) != len(want) {
			t.Fatalf("write attempts at %v, want at %v seconds", times, want)
		}
		for i, w := range want {
			if times[i] != w*time.Second {
				t.Errorf("attempt %d at %v, want %v", i+1, times[i], w*time.Second)
			}
		}
		shutdown(t, p)
		if req, _, _ := fs.totals(); req != 1 {
			t.Errorf("requests = %d, want 1 after the store recovered", req)
		}
	})
}

func TestEventsFoldWhileStoreDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := newFakeStore()
		fs.failAll = true
		// BatchSize 50 makes the writer attempt (and fail) a flush early, so the
		// test covers "keeps folding after a failed write".
		p := New(fs, Options{QueueSize: 16, BatchSize: 50})
		p.Start(context.Background())
		const n = 300
		for i := range n {
			p.Emit(testEvent(fmt.Sprintf("f%d", i%5)))
			synctest.Wait() // the writer folds each one while writes fail
		}
		s := p.Stats()
		if s.OverflowFolded != 0 || s.Queued != n {
			t.Errorf("OverflowFolded = %d, Queued = %d, want 0, %d: the queue must keep draining", s.OverflowFolded, s.Queued, n)
		}
		if s.FlushErrors == 0 {
			t.Error("FlushErrors = 0, want the store to have been tried")
		}
		fs.mu.Lock()
		fs.failAll = false
		fs.mu.Unlock()
		shutdown(t, p)
		if req, _, _ := fs.totals(); req != n {
			t.Errorf("requests = %d, want %d after recovery", req, n)
		}
	})
}

func TestInvalidRowIsDroppedOthersWritten(t *testing.T) {
	fs := newFakeStore()
	fs.invalid = func(r store.UsageRollup) bool { return r.KeyID == "bad" }
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	for _, k := range []string{"good1", "bad", "good2"} {
		p.Emit(testEvent(k))
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got := p.Stats().RowsRejected; got != 1 {
		t.Errorf("RowsRejected = %d, want 1", got)
	}
	if !fs.hasKey("good1") || !fs.hasKey("good2") || fs.hasKey("bad") {
		t.Error("want good1 and good2 written and bad dropped")
	}
	calls := fs.callCount()
	if calls != 4 { // one batch, then one write per row
		t.Errorf("writes = %d, want 4", calls)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fs.callCount(); got != calls {
		t.Errorf("a second Flush wrote again (%d -> %d): the rejected row must not retry forever", calls, got)
	}
}

func TestTraceWriterFailureDoesNotAffectCounters(t *testing.T) {
	fs := newFakeStore()
	tw := &fakeTraces{fail: true}
	p := startPipe(t, fs, Options{FlushInterval: time.Hour, Traces: tw})
	for i := range 5 {
		ev := testEvent(fmt.Sprintf("t%d", i))
		ev.Trace = &Trace{Request: []byte("q")}
		p.Emit(ev)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if req, _, _ := fs.totals(); req != 5 {
		t.Errorf("requests = %d, want 5", req)
	}
	if got := p.Stats().BodiesDropped; got != 5 {
		t.Errorf("BodiesDropped = %d, want 5", got)
	}
}

func TestTraceBufferFullDropsTraceNotCounters(t *testing.T) {
	fs := newFakeStore()
	tw := &fakeTraces{}
	p := startPipe(t, fs, Options{FlushInterval: time.Hour, Traces: tw, TraceBuffer: 2})
	for i := range 3 {
		ev := testEvent(fmt.Sprintf("tb%d", i))
		ev.Trace = &Trace{Request: []byte("q")}
		p.Emit(ev)
	}
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := len(tw.received()); got != 2 {
		t.Errorf("trace writer got %d events, want 2", got)
	}
	if got := p.Stats().BodiesDropped; got != 1 {
		t.Errorf("BodiesDropped = %d, want 1", got)
	}
	if req, _, _ := fs.totals(); req != 3 {
		t.Errorf("requests = %d, want all 3", req)
	}
}

func TestFlushLogsNoSecrets(t *testing.T) {
	fs := newFakeStore()
	fs.failAll = true
	tw := &fakeTraces{fail: true}
	buf := &syncBuf{}
	log := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := startPipe(t, fs, Options{FlushInterval: time.Hour, Traces: tw, Logger: log})

	const keySentinel, tagSentinel, bodySentinel = "SENTINEL_KEY_ID", "SENTINEL_TAG_VALUE", "SENTINEL_BODY_TEXT"
	ev := testEvent(keySentinel)
	ev.Tags = map[string]string{"team": tagSentinel}
	ev.Trace = &Trace{Request: []byte(bodySentinel), Response: []byte(bodySentinel)}
	p.Emit(ev)
	if err := p.Flush(t.Context()); err == nil {
		t.Fatal("Flush succeeded, want the store error")
	}
	out := buf.String()
	for _, want := range []string{"usage flush failed", `"rows"`, "boom"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{keySentinel, tagSentinel, bodySentinel} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains %q:\n%s", secret, out)
		}
	}
}

// A log database that hangs must not hold up usage rollups, and the bodies it
// holds up stay within TraceBytes.
func TestSlowTraceWriterDoesNotStallRollups(t *testing.T) {
	fs := newFakeStore()
	release := make(chan struct{})
	tw := &blockedTraces{release: release, entered: make(chan struct{}, 1)}
	p := startPipe(t, fs, Options{FlushInterval: time.Millisecond, Traces: tw, TraceBytes: 4})
	t.Cleanup(func() { close(release) })

	ev := testEvent("k1")
	ev.Trace = &Trace{Request: []byte("abcd")}
	p.Emit(ev)
	<-tw.entered
	ev = testEvent("k2")
	ev.Trace = &Trace{Request: []byte("e")}
	p.Emit(ev) // over the byte budget: the body is shed, the counters are not
	deadline := time.Now().Add(5 * time.Second)
	for p.Stats().FlushedEvents < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("rollups stalled behind the trace write: %+v", p.Stats())
		}
		time.Sleep(time.Millisecond)
	}
	if got := p.Stats().BodiesDropped; got != 1 {
		t.Fatalf("BodiesDropped = %d, want 1", got)
	}
}

type blockedTraces struct {
	release <-chan struct{}
	entered chan struct{}
}

func (b *blockedTraces) WriteTraces(context.Context, []Event) error {
	b.entered <- struct{}{}
	<-b.release
	return nil
}
