package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// RollupWriter is the slice of store.Usage the writer needs.
type RollupWriter interface {
	UpsertUsageRollups(ctx context.Context, rows []store.UsageRollup) error
}

// TraceWriter persists traced events. It is optional; WI-29 supplies one.
// WriteTraces receives only events whose Trace is non-nil.
type TraceWriter interface {
	WriteTraces(ctx context.Context, batch []Event) error
}

// Defaults for Options. Zero values in Options mean these.
const (
	DefaultQueueSize      = 8192
	defaultBodyWatermark  = 0.75
	defaultBatchSize      = 500
	defaultFlushInterval  = time.Second
	defaultFlushTimeout   = 10 * time.Second
	defaultMaxBackoff     = 30 * time.Second
	defaultMaxTagSlices   = 4
	defaultMaxPendingRows = 50_000
	defaultTraceBuffer    = 256
	defaultTraceBytes     = 64 << 20
	// traceBatch is how many buffered traces are handed over without waiting
	// for the next flush; traceJobs bounds the batches waiting to be written.
	traceBatch     = 64
	traceJobs      = 2
	initialBackoff = time.Second
	summaryEvery   = 10 * time.Second
	lateLogEvery   = time.Second
)

// Options are the pipeline tunables. Zero values mean the default.
type Options struct {
	QueueSize      int           // default 8192; bounded queue of events
	BodyWatermark  float64       // default 0.75; queue fill at which bodies are shed
	BatchSize      int           // default 500; events folded since the last flush that trigger one
	FlushInterval  time.Duration // default 1s
	FlushTimeout   time.Duration // default 10s; bounds one store write
	MaxBackoff     time.Duration // default 30s; cap on the retry delay after a failed write
	MaxTagSlices   int           // default 4; tag rows written per event
	MaxPendingRows int           // default 50_000; cap on tag-slice rows held in memory
	TraceBuffer    int           // default 256; traced events held for the TraceWriter
	TraceBytes     int64         // default 64 MiB; body bytes held at once, over it bodies are shed
	// Traces receives traced events. Nil means bodies are stripped on arrival
	// and never held.
	Traces TraceWriter
	// Logger receives pipeline logs. Nil discards them.
	Logger *slog.Logger
	// Now is the clock. Tests only; default time.Now.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.QueueSize <= 0 {
		o.QueueSize = DefaultQueueSize
	}
	if o.BodyWatermark <= 0 || o.BodyWatermark > 1 {
		o.BodyWatermark = defaultBodyWatermark
	}
	if o.BatchSize <= 0 {
		o.BatchSize = defaultBatchSize
	}
	if o.FlushInterval <= 0 {
		o.FlushInterval = defaultFlushInterval
	}
	if o.FlushTimeout <= 0 {
		o.FlushTimeout = defaultFlushTimeout
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = defaultMaxBackoff
	}
	if o.MaxTagSlices <= 0 {
		o.MaxTagSlices = defaultMaxTagSlices
	}
	if o.MaxPendingRows <= 0 {
		o.MaxPendingRows = defaultMaxPendingRows
	}
	if o.TraceBuffer <= 0 {
		o.TraceBuffer = defaultTraceBuffer
	}
	if o.TraceBytes <= 0 {
		o.TraceBytes = defaultTraceBytes
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// size is the body bytes a trace holds.
func (t *Trace) size() int64 { return int64(len(t.Request) + len(t.Response)) }

// Stats are cumulative pipeline counters, safe to read at any time.
type Stats struct {
	// Emitted counts every Emit call. Queued counts events that went through
	// the queue and OverflowFolded those folded directly because it was full.
	Emitted, Queued, OverflowFolded int64
	// BodiesDropped counts traces shed under load, on a full trace buffer or
	// after a failed trace write. LateEvents counts events emitted after
	// Shutdown began.
	BodiesDropped, LateEvents int64
	// TagSlicesDropped counts tag-slice rows refused at MaxPendingRows.
	TagSlicesDropped int64
	// FlushedEvents and FlushedRows count what reached the store.
	FlushedEvents, FlushedRows int64
	// FlushErrors counts failed store writes; RowsRejected counts rows the
	// store refused as invalid and the writer dropped.
	FlushErrors, RowsRejected int64
	// LostRows counts pending rows (and queued events, each at least one row)
	// abandoned when the pipeline stopped without a successful final flush.
	LostRows int64
	// UnpricedEvents counts events that carry usage but had no model price,
	// so their cost was recorded as 0.
	UnpricedEvents int64
}

// flushReq asks the writer to flush everything queued so far.
type flushReq struct {
	ctx  context.Context
	done chan error // cap 1
}

// Pipeline is a Sink backed by a bounded queue and one batch-writer goroutine.
//
// When the queue is full, Emit never blocks and never drops a counter: it
// strips the event's Trace (bodies go first, from BodyWatermark upward) and
// folds the event straight into a mutex-guarded overflow aggregator that the
// writer merges at its next flush.
type Pipeline struct {
	opts Options
	w    RollupWriter

	in      chan item
	wmLevel int // queue length at which bodies are shed

	mu     sync.RWMutex // read-held by Emit; Shutdown takes the write lock
	closed bool

	ovMu     sync.Mutex
	overflow *aggregator

	guardMu   sync.Mutex
	guardHits map[guardHitKey]int64

	emitted, queued, overflowFolded atomic.Int64
	bodiesDropped, lateEvents       atomic.Int64
	tagSlicesDropped                atomic.Int64
	flushedEvents, flushedRows      atomic.Int64
	flushErrors, rowsRejected       atomic.Int64
	lostRows                        atomic.Int64
	unpricedEvents                  atomic.Int64
	traceBytes                      atomic.Int64 // body bytes held for the TraceWriter
	pendingRows                     atomic.Int64 // len(agg.rows), mirrored for Shutdown's deadline path
	lastLate                        atomic.Int64 // unix nanos of the last late-event log

	flushReq chan flushReq
	stop     chan struct{}
	done     chan struct{}

	startOnce sync.Once
	stopOnce  sync.Once
	stopCtx   context.Context //nolint:containedctx // handed to the writer goroutine once, by Shutdown
	finalErr  error           // written by the writer before done closes

	// Owned by the writer goroutine.
	guardW      GuardrailWriter // nil when the store keeps no guardrail counts
	guardRetry  time.Time
	guardPruned time.Time

	agg      *aggregator
	recent   []store.RecentRequest
	recentW  RecentWriter // nil when the store keeps no recent requests
	traceBuf []Event
	traces   chan traceJob // to the trace goroutine; nil without a TraceWriter
	backoff  time.Duration
	nextTry  time.Time
	lastLog  time.Time
	lastSnap Stats
}

var _ Sink = (*Pipeline)(nil)

// New returns an unstarted Pipeline that writes rollups to w.
func New(w RollupWriter, o Options) *Pipeline {
	o = o.withDefaults()
	recentW, _ := w.(RecentWriter)
	guardW, _ := w.(GuardrailWriter)
	return &Pipeline{
		guardW:   guardW,
		recentW:  recentW,
		opts:     o,
		w:        w,
		in:       make(chan item, o.QueueSize),
		wmLevel:  max(1, int(math.Ceil(o.BodyWatermark*float64(o.QueueSize)))),
		overflow: newAggregator(),
		flushReq: make(chan flushReq),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		agg:      newAggregator(),
	}
}

// Start launches the writer goroutine. Cancelling ctx abandons the pipeline
// without a final flush; Shutdown is the orderly stop. Start is idempotent.
func (p *Pipeline) Start(ctx context.Context) {
	p.startOnce.Do(func() { go p.run(ctx) })
}

// Emit implements Sink. It never blocks and never does I/O.
//
// Stages, stopping at the first that applies:
//  0. the pipeline is shut down: count a late event and return;
//  1. a Trace with no TraceWriter is stripped (nowhere to send it);
//  2. a Trace while the queue is at or above the body watermark is stripped
//     and counted in BodiesDropped, and the event continues;
//  3. the event is queued;
//  4. the queue is full: the Trace is stripped and the event is folded into
//     the overflow aggregator, so its counters are kept.
func (p *Pipeline) Emit(ev Event) {
	p.emitted.Add(1)
	if ev.UsageSource != UsageNone && !ev.Priced {
		p.unpricedEvents.Add(1)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		p.lateEvents.Add(1)
		p.logLate()
		return
	}
	if ev.Trace != nil {
		switch {
		case p.opts.Traces == nil:
			ev.Trace = nil
		case len(p.in) >= p.wmLevel:
			ev.Trace = nil
			p.bodiesDropped.Add(1)
		case p.traceBytes.Add(ev.Trace.size()) > p.opts.TraceBytes:
			p.releaseTrace(ev.Trace)
			ev.Trace = nil
			p.bodiesDropped.Add(1)
		}
	}
	if ev.Time.IsZero() {
		ev.Time = p.opts.Now()
	}
	it := item{tags: sliceTags(ev.Tags, p.opts.MaxTagSlices)}
	ev.Tags = nil // the pipeline holds no reference to the caller's map
	it.ev = ev
	select {
	case p.in <- it:
		p.queued.Add(1)
		return
	default:
	}
	if it.ev.Trace != nil {
		p.releaseTrace(it.ev.Trace)
		it.ev.Trace = nil
		p.bodiesDropped.Add(1)
	}
	p.ovMu.Lock()
	dropped := p.overflow.add(it, p.opts.MaxTagSlices, p.opts.MaxPendingRows)
	p.ovMu.Unlock()
	p.overflowFolded.Add(1)
	if dropped > 0 {
		p.tagSlicesDropped.Add(int64(dropped))
	}
}

// releaseTrace returns a trace's bytes to the budget.
func (p *Pipeline) releaseTrace(t *Trace) { p.traceBytes.Add(-t.size()) }

// logLate logs a late event at most once per second.
func (p *Pipeline) logLate() {
	now := p.opts.Now().UnixNano()
	last := p.lastLate.Load()
	if now-last < int64(lateLogEvery) || !p.lastLate.CompareAndSwap(last, now) {
		return
	}
	p.opts.Logger.Warn("usage event emitted after shutdown; dropped", "late_events", p.lateEvents.Load())
}

// Flush writes everything emitted before the call to the store and returns the
// write's error. It needs a started pipeline. It is for tests and for
// Shutdown's callers that want rollups visible now.
func (p *Pipeline) Flush(ctx context.Context) error {
	r := flushReq{ctx: ctx, done: make(chan error, 1)}
	select {
	case p.flushReq <- r:
	case <-p.done:
		return errStopped
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-r.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

var errStopped = errors.New("telemetry: pipeline stopped")

// Shutdown stops accepting events, waits out in-flight Emit calls, drains the
// queue and does one forced final flush bounded by ctx. If the flush fails or
// ctx ends first it returns the error, and Stats().LostRows says how much was
// left. Shutdown is idempotent.
func (p *Pipeline) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()

	p.stopOnce.Do(func() {
		p.stopCtx = ctx
		p.startOnce.Do(func() { go p.run(context.Background()) })
		close(p.stop)
	})
	select {
	case <-p.done:
		return p.finalErr
	case <-ctx.Done():
		select {
		case <-p.done:
			return p.finalErr
		default:
		}
		p.lostRows.Store(p.pendingRows.Load() + p.overflowRows() + int64(len(p.in)))
		p.opts.Logger.Error("usage flush failed at shutdown", "rows", p.lostRows.Load(), "error", ctx.Err())
		return ctx.Err()
	}
}

// overflowRows returns the number of rows waiting in the overflow aggregator.
func (p *Pipeline) overflowRows() int64 {
	p.ovMu.Lock()
	defer p.ovMu.Unlock()
	return int64(len(p.overflow.rows))
}

// Stats returns a snapshot of the pipeline counters.
func (p *Pipeline) Stats() Stats {
	return Stats{
		Emitted:          p.emitted.Load(),
		Queued:           p.queued.Load(),
		OverflowFolded:   p.overflowFolded.Load(),
		BodiesDropped:    p.bodiesDropped.Load(),
		LateEvents:       p.lateEvents.Load(),
		TagSlicesDropped: p.tagSlicesDropped.Load(),
		FlushedEvents:    p.flushedEvents.Load(),
		FlushedRows:      p.flushedRows.Load(),
		FlushErrors:      p.flushErrors.Load(),
		RowsRejected:     p.rowsRejected.Load(),
		LostRows:         p.lostRows.Load(),
		UnpricedEvents:   p.unpricedEvents.Load(),
	}
}
