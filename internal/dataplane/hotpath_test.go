package dataplane

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// TestHotPathNoStoreAccess is the request-level proof that the hot path never
// touches the database: the store is closed after the snapshot is built, and
// non-stream and stream requests still succeed.
func TestHotPathNoStoreAccess(t *testing.T) {
	var calls atomic.Int32
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		// The first request below is non-stream, the second is a stream.
		if calls.Add(1) == 2 {
			sseFrames(w, roleChunk, chunkJSON("ok"), finishChunk, usageChunk, "[DONE]")
			return
		}
		okChat(w, r)
	}, envOpts{})

	mgr := snapshot.NewManager(e.st, e.dec, snapshot.Options{})
	must(t, mgr.Start(t.Context()))
	t.Cleanup(mgr.Stop)
	h := NewHandler(Deps{Snapshots: mgr.Holder(), Providers: e.reg, Usage: e.events})
	e.handler = h
	srv := e.server()

	must(t, e.st.Close())

	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("non-stream after store close: %d %s", resp.StatusCode, body)
	}
	resp = e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream after store close: %d %s", resp.StatusCode, body)
	}
	for range 2 {
		if ev := e.events.next(t); ev.Outcome != "ok" {
			t.Errorf("event = %+v", ev)
		}
	}
}

// TestHotPathPricedRequestNoStoreAccess is the same invariant with a catalogue
// wired in: pricing a request reads only memory, so non-stream and stream
// requests succeed, and are priced, after the store is closed.
func TestHotPathPricedRequestNoStoreAccess(t *testing.T) {
	e := newPricedEnv(t, usage3in1out)
	mgr := snapshot.NewManager(e.st, e.dec, snapshot.Options{})
	must(t, mgr.Start(t.Context()))
	t.Cleanup(mgr.Stop)
	e.handler = NewHandler(Deps{Snapshots: mgr.Holder(), Providers: e.reg, Usage: e.events, Pricing: testCatalog(t)})
	srv := e.server()

	must(t, e.st.Close())

	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("non-stream after store close: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("x-gw-cost") == "" {
		t.Error("priced non-stream response lacks x-gw-cost")
	}
	resp = e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 || !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream after store close: %d %s", resp.StatusCode, body)
	}
	for range 2 {
		if ev := e.events.next(t); !ev.Priced || ev.CostNanoUSD != costFor3In1Out {
			t.Errorf("event = %+v, want priced cost %d", ev, costFor3In1Out)
		}
	}
}

// guardedWriter is a telemetry.RollupWriter that fails the test when it is
// called before the test allows it, and records what it receives after.
type guardedWriter struct {
	t       *testing.T
	allowed atomic.Bool
	calls   atomic.Int32
	mu      sync.Mutex
	rows    []store.UsageRollup
}

func (w *guardedWriter) UpsertUsageRollups(_ context.Context, rows []store.UsageRollup) error {
	w.calls.Add(1)
	if !w.allowed.Load() {
		w.t.Error("usage writer touched the store while a request was in flight")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rows = append(w.rows, rows...)
	return nil
}

// TestHotPathUsagePipelineNoStoreAccess wires the handler to a real
// telemetry.Pipeline: requests only enqueue. The writer is not called until the
// test flushes, and then the rollups carry both requests.
func TestHotPathUsagePipelineNoStoreAccess(t *testing.T) {
	var calls atomic.Int32
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			sseFrames(w, roleChunk, chunkJSON("ok"), finishChunk, usageChunk, "[DONE]")
			return
		}
		okChat(w, r)
	}, envOpts{})

	mgr := snapshot.NewManager(e.st, e.dec, snapshot.Options{})
	must(t, mgr.Start(t.Context()))
	t.Cleanup(mgr.Stop)

	gw := &guardedWriter{t: t}
	pipe := telemetry.New(gw, telemetry.Options{FlushInterval: time.Hour})
	pipe.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = pipe.Shutdown(ctx)
	})
	e.handler = NewHandler(Deps{Snapshots: mgr.Holder(), Providers: e.reg, Usage: pipe})
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("non-stream: %d %s", resp.StatusCode, body)
	}
	resp = e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 || !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream: %d %s", resp.StatusCode, body)
	}
	if got := gw.calls.Load(); got != 0 {
		t.Fatalf("store calls during requests = %d, want 0", got)
	}

	// The stream's event is emitted as the handler returns, which can be just
	// after the client reads [DONE]. Wait (bounded) until both are in.
	deadline := time.Now().Add(5 * time.Second)
	for pipe.Stats().Emitted < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := pipe.Stats().Emitted; got != 2 {
		t.Fatalf("events emitted = %d, want 2", got)
	}
	gw.allowed.Store(true)
	must(t, pipe.Flush(t.Context()))
	gw.mu.Lock()
	defer gw.mu.Unlock()
	var requests int64
	for _, r := range gw.rows {
		if r.Tag == "" {
			requests += r.Requests
		}
	}
	if requests != 2 {
		t.Errorf("flushed requests = %d, want 2", requests)
	}
}

// TestChatAdmissionHotPathNoStoreAccess proves admission reads only memory:
// with a limit and a budget configured, the store is closed and requests still
// come out as configured, 200s then the 429 of an exhausted RPM bucket.
func TestChatAdmissionHotPathNoStoreAccess(t *testing.T) {
	e, up := pricedAdmissionEnv(t, usage3in1out)
	e.keyPolicy(`{"rate_limits":{"rpm":2}}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	must(t, e.st.Close())
	if err := e.st.Ping(t.Context()); err == nil {
		t.Fatal("store still answers after Close; the closed-database leg proves nothing")
	}

	for i, want := range []int{200, 200, 429} {
		resp := e.do(srv, chatBody("mock/gpt-test", ""))
		if body := readAll(t, resp.Body); resp.StatusCode != want {
			t.Fatalf("request %d after store close: %d %s, want %d", i, resp.StatusCode, body, want)
		}
	}
	if got := up.calls.Load(); got != 2 {
		t.Errorf("upstream called %d times, want 2", got)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Spent != 2*costFor3In1Out || got.Reserved != 0 {
		t.Errorf("budget = %+v", got)
	}
}
