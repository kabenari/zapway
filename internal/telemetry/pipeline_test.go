package telemetry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

var errBoom = errors.New("boom")

// fakeStore is an in-memory RollupWriter. It models the store contract: a
// failed batch writes nothing, and a successful one adds into existing rows.
type fakeStore struct {
	mu      sync.Mutex
	gate    chan struct{} // non-nil: writes block until it is closed
	release func()        // closes gate; set by gateStore
	entered chan struct{} // a token per write that started (cap 64, non-blocking send)
	failN   int           // the next failN writes fail
	failAll bool          // every write fails
	invalid func(store.UsageRollup) bool
	calls   int
	times   []time.Duration // time since start of each write attempt
	start   time.Time
	rows    map[string]*store.UsageRollup
}

func newFakeStore() *fakeStore {
	return &fakeStore{entered: make(chan struct{}, 64), start: time.Now(), rows: map[string]*store.UsageRollup{}}
}

func (f *fakeStore) UpsertUsageRollups(_ context.Context, rows []store.UsageRollup) error {
	f.mu.Lock()
	f.calls++
	f.times = append(f.times, time.Since(f.start))
	gate := f.gate
	f.mu.Unlock()
	select {
	case f.entered <- struct{}{}:
	default:
	}
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAll {
		return errBoom
	}
	if f.failN > 0 {
		f.failN--
		return errBoom
	}
	if f.invalid != nil && slices.ContainsFunc(rows, f.invalid) {
		return fmt.Errorf("%w: rejected row", store.ErrInvalid)
	}
	for _, r := range rows {
		k := fmt.Sprintf("%d|%s|%s|%s|%s|%s|%d|%s", r.BucketStart.Unix(), r.KeyID, r.UserID, r.TeamID, r.Provider, r.Model, r.Status, r.Tag)
		cur, ok := f.rows[k]
		if !ok {
			c := r
			f.rows[k] = &c
			continue
		}
		cur.Requests += r.Requests
		cur.InputTokens += r.InputTokens
		cur.OutputTokens += r.OutputTokens
		cur.CachedTokens += r.CachedTokens
		cur.LatencyMsSum += r.LatencyMsSum
		for i := range cur.LatencyBuckets {
			cur.LatencyBuckets[i] += r.LatencyBuckets[i]
		}
	}
	return nil
}

// totals sums the tag="" rows, the reader rule for totals.
func (f *fakeStore) totals() (requests, in, out int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rows {
		if r.Tag == "" {
			requests += r.Requests
			in += r.InputTokens
			out += r.OutputTokens
		}
	}
	return
}

func (f *fakeStore) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeStore) hasKey(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rows {
		if r.Tag == "" && r.KeyID == key && r.Requests > 0 {
			return true
		}
	}
	return false
}

// fakeTraces is a TraceWriter that records what it receives.
type fakeTraces struct {
	mu   sync.Mutex
	got  []Event
	fail bool
}

func (f *fakeTraces) WriteTraces(_ context.Context, batch []Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("trace boom")
	}
	f.got = append(f.got, batch...)
	return nil
}

func (f *fakeTraces) received() []Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Event(nil), f.got...)
}

// startPipe starts a pipeline on a background context and registers a bounded
// Shutdown for cleanup. Tests that gate the store register the gate's release
// afterwards, so it runs first.
func startPipe(t *testing.T, w RollupWriter, o Options) *Pipeline {
	t.Helper()
	p := New(w, o)
	p.Start(context.Background())
	t.Cleanup(func() {
		// Open a still-shut gate first, whatever order the cleanups were
		// registered in, so Shutdown is not left waiting on a blocked store.
		if fs, ok := w.(*fakeStore); ok {
			fs.mu.Lock()
			release := fs.release
			fs.mu.Unlock()
			if release != nil {
				release()
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = p.Shutdown(ctx)
	})
	return p
}

// gateStore shuts the store's gate and returns the function that opens it.
func gateStore(t *testing.T, fs *fakeStore) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	fs.mu.Lock()
	fs.gate = gate
	fs.mu.Unlock()
	release = sync.OnceFunc(func() { close(gate) })
	fs.mu.Lock()
	fs.release = release
	fs.mu.Unlock()
	t.Cleanup(release)
	return release
}

// blockWriter leaves the writer goroutine blocked inside a store write, so
// nothing drains the queue. It emits one "seed" event, which the caller must
// count in the expected totals.
func blockWriter(t *testing.T, p *Pipeline, fs *fakeStore) {
	t.Helper()
	p.Emit(testEvent("seed"))
	go func() { _ = p.Flush(context.Background()) }()
	select {
	case <-fs.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("writer never entered the store")
	}
}

func shutdown(t *testing.T, p *Pipeline) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestEmitNeverBlocks(t *testing.T) {
	fs := newFakeStore()
	release := gateStore(t, fs)
	p := startPipe(t, fs, Options{QueueSize: 16, FlushInterval: time.Hour})

	const goroutines, per = 8, 1250
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range per {
				p.Emit(testEvent(fmt.Sprintf("k%d-%d", g, i%7)))
			}
		})
	}
	wg.Wait() // returns only if no Emit blocked on the gated store
	if got := p.Stats().Emitted; got != goroutines*per {
		t.Fatalf("Emitted = %d, want %d", got, goroutines*per)
	}
	release()
	shutdown(t, p)
	if req, _, _ := fs.totals(); req != goroutines*per {
		t.Errorf("requests = %d, want %d", req, goroutines*per)
	}
}

func TestEmitCopiesTags(t *testing.T) {
	fs := newFakeStore()
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	tags := map[string]string{"team": "original"}
	ev := testEvent("k")
	ev.Tags = tags
	p.Emit(ev)
	tags["team"] = "mutated"
	tags["extra"] = "late"
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	seen := map[string]bool{}
	for _, r := range fs.rows {
		seen[r.Tag] = true
	}
	if !seen["team=original"] || len(seen) != 2 { // total row + one slice row
		t.Errorf("tags written = %v, want only \"\" and team=original", seen)
	}
}

func TestEmitStripsTraceWhenNoTraceWriter(t *testing.T) {
	fs := newFakeStore()
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	ev := testEvent("k")
	ev.Trace = &Trace{Request: []byte("req"), Response: []byte("resp")}
	p.Emit(ev)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := p.Stats().BodiesDropped; got != 0 {
		t.Errorf("BodiesDropped = %d, want 0: nothing was lost, there was nowhere to send it", got)
	}
	if req, in, out := fs.totals(); req != 1 || in != 3 || out != 2 {
		t.Errorf("totals = %d/%d/%d, want 1/3/2", req, in, out)
	}
}

func TestPipelineBodyWatermark(t *testing.T) {
	fs := newFakeStore()
	release := gateStore(t, fs)
	tw := &fakeTraces{}
	p := startPipe(t, fs, Options{QueueSize: 8, BodyWatermark: 0.5, FlushInterval: time.Hour, Traces: tw})
	blockWriter(t, p, fs)

	for i := range 8 { // fill 0..7 as each is emitted
		ev := testEvent(fmt.Sprintf("w%d", i))
		ev.Trace = &Trace{Request: []byte{byte(i)}}
		p.Emit(ev)
	}
	s := p.Stats()
	if s.BodiesDropped != 4 {
		t.Errorf("BodiesDropped = %d, want 4 (fill 4..7 at watermark 4)", s.BodiesDropped)
	}
	if s.OverflowFolded != 0 {
		t.Errorf("OverflowFolded = %d, want 0: every event still fits the queue", s.OverflowFolded)
	}
	if s.Queued != 9 {
		t.Errorf("Queued = %d, want 9", s.Queued)
	}
	release()
	shutdown(t, p)
	got := tw.received()
	if len(got) != 4 {
		t.Fatalf("trace writer got %d events, want the 4 below the watermark", len(got))
	}
	for i, ev := range got {
		if ev.KeyID != fmt.Sprintf("w%d", i) || ev.Trace == nil {
			t.Errorf("trace %d = %q (trace %v), want w%d with a trace", i, ev.KeyID, ev.Trace, i)
		}
	}
	if req, _, _ := fs.totals(); req != 9 {
		t.Errorf("requests = %d, want 9: bodies were shed, counters were not", req)
	}
}

func TestPipelineOverflowKeepsCounters(t *testing.T) {
	fs := newFakeStore()
	release := gateStore(t, fs)
	p := startPipe(t, fs, Options{QueueSize: 16, FlushInterval: time.Hour})
	blockWriter(t, p, fs)

	const n = 200
	for i := range n {
		ev := testEvent(fmt.Sprintf("o%d", i%5))
		ev.Usage.PromptTokens = i + 1
		p.Emit(ev)
	}
	if p.Stats().OverflowFolded == 0 {
		t.Fatal("OverflowFolded = 0, want the queue to have overflowed")
	}
	release()
	shutdown(t, p)
	wantIn := int64(3) // the seed event
	for i := range n {
		wantIn += int64(i + 1)
	}
	req, in, out := fs.totals()
	if req != n+1 || in != wantIn || out != 2*(n+1) {
		t.Errorf("totals = %d/%d/%d, want %d/%d/%d", req, in, out, n+1, wantIn, 2*(n+1))
	}
	if s := p.Stats(); s.LostRows != 0 {
		t.Errorf("LostRows = %d, want 0", s.LostRows)
	}
}

// TestPipelineDropsBodiesBeforeCounters is the load half of WI-9's done-when:
// with the store stalled and the queue tiny, bodies are shed and not one
// counter is lost.
func TestPipelineDropsBodiesBeforeCounters(t *testing.T) {
	fs := newFakeStore()
	release := gateStore(t, fs)
	tw := &fakeTraces{}
	p := startPipe(t, fs, Options{QueueSize: 64, FlushInterval: time.Hour, Traces: tw})

	const goroutines, per = 8, 2500
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range per {
				ev := testEvent(fmt.Sprintf("g%d-%d", g, i))
				ev.Tags = map[string]string{"team": fmt.Sprintf("t%d", g), "env": "prod"}
				ev.Trace = &Trace{Request: []byte("request body"), Response: []byte("response body")}
				p.Emit(ev)
			}
		})
	}
	wg.Wait()
	release()
	shutdown(t, p)

	const total = goroutines * per
	req, in, out := fs.totals()
	if req != total || in != 3*total || out != 2*total {
		t.Errorf("totals = %d/%d/%d, want %d/%d/%d: a counter was dropped", req, in, out, total, 3*total, 2*total)
	}
	s := p.Stats()
	if s.BodiesDropped == 0 {
		t.Error("BodiesDropped = 0, want bodies shed under load")
	}
	got := tw.received()
	if len(got) >= total {
		t.Errorf("trace writer got %d of %d traced events, want fewer", len(got), total)
	}
	for _, ev := range got {
		if !fs.hasKey(ev.KeyID) {
			t.Fatalf("traced event %q has no counters in the rollups", ev.KeyID)
		}
	}
	if s.LostRows != 0 || s.LateEvents != 0 {
		t.Errorf("LostRows = %d, LateEvents = %d, want 0, 0", s.LostRows, s.LateEvents)
	}
	t.Logf("emitted=%d bodies_dropped=%d traces_kept=%d overflow_folded=%d", s.Emitted, s.BodiesDropped, len(got), s.OverflowFolded)
}

func TestPipelineShutdownDrains(t *testing.T) {
	fs := newFakeStore()
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	for i := range 10 {
		p.Emit(testEvent(fmt.Sprintf("d%d", i)))
	}
	shutdown(t, p)
	if req, _, _ := fs.totals(); req != 10 {
		t.Errorf("requests = %d, want 10 written by Shutdown", req)
	}
	shutdown(t, p) // idempotent
}

func TestPipelineEmitAfterShutdown(t *testing.T) {
	fs := newFakeStore()
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	shutdown(t, p)
	p.Emit(testEvent("late"))
	if got := p.Stats().LateEvents; got != 1 {
		t.Errorf("LateEvents = %d, want 1", got)
	}
	if req, _, _ := fs.totals(); req != 0 {
		t.Errorf("requests = %d, want 0", req)
	}
}

func TestPipelineShutdownDeadline(t *testing.T) {
	fs := newFakeStore()
	_ = gateStore(t, fs) // never opened by the test body: the store blocks "forever"
	p := startPipe(t, fs, Options{FlushInterval: time.Hour})
	for i := range 5 {
		p.Emit(testEvent(fmt.Sprintf("x%d", i)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := p.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v, want deadline exceeded", err)
	}
	if got := p.Stats().LostRows; got == 0 {
		t.Error("LostRows = 0, want the abandoned rows recorded")
	}
}

func TestPipelineShutdownWaitsForInFlightEmit(t *testing.T) {
	fs := newFakeStore()
	p := startPipe(t, fs, Options{QueueSize: 64, FlushInterval: time.Hour})
	var stop atomic.Bool
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := 0; !stop.Load(); i++ {
				p.Emit(testEvent(fmt.Sprintf("s%d-%d", g, i%3)))
			}
		})
	}
	for p.Stats().Emitted < 200 {
		time.Sleep(time.Millisecond) // let the emitters get going; not a sync point
	}
	shutdown(t, p)
	stop.Store(true)
	wg.Wait()
	s := p.Stats()
	req, _, _ := fs.totals()
	if req != s.Emitted-s.LateEvents {
		t.Errorf("requests = %d, emitted = %d, late = %d: an Emit that began before Shutdown was lost", req, s.Emitted, s.LateEvents)
	}
}

func TestPipelineNoGoroutineLeak(t *testing.T) {
	fs := newFakeStore()
	p := New(fs, Options{FlushInterval: time.Hour})
	p.Start(context.Background())
	p.Emit(testEvent("k"))
	shutdown(t, p)
	select {
	case <-p.done:
	default:
		t.Fatal("writer goroutine still running after Shutdown")
	}
}
