package telemetry

import (
	"context"
	"errors"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// traceJob is one batch for the trace goroutine. done, when set, is closed once
// the batch and every batch before it has been written or dropped.
type traceJob struct {
	ctx   context.Context //nolint:containedctx // bounds this one write
	batch []Event
	done  chan struct{}
}

// run is the single writer goroutine. It owns agg and traceBuf. It stops on
// Shutdown (after a final flush) or on ctx cancel (without one).
func (p *Pipeline) run(ctx context.Context) {
	defer close(p.done)
	if p.opts.Traces != nil {
		p.traces = make(chan traceJob, traceJobs)
		go p.writeTraces()
		defer close(p.traces)
	}
	tick := time.NewTicker(p.opts.FlushInterval)
	defer tick.Stop()
	for {
		select {
		case it := <-p.in:
			p.fold(it)
			if len(p.traceBuf) >= traceBatch {
				p.handOffTraces(ctx)
			}
			if p.agg.events >= int64(p.opts.BatchSize) && !p.backingOff() {
				_ = p.flush(ctx, false)
			}
		case <-tick.C:
			_ = p.flush(ctx, false)
			p.maybeLogSummary()
		case r := <-p.flushReq:
			p.drainQueued()
			err := p.flush(r.ctx, true)
			p.awaitTraces(r.ctx)
			r.done <- err
		case <-p.stop:
			p.drainQueued()
			p.finalErr = p.flush(p.stopCtx, true)
			p.awaitTraces(p.stopCtx)
			if p.finalErr != nil {
				p.lostRows.Store(int64(len(p.agg.rows)))
				p.opts.Logger.Error("usage flush failed at shutdown", "rows", len(p.agg.rows), "error", p.finalErr)
			}
			return
		case <-ctx.Done():
			p.lostRows.Store(int64(len(p.agg.rows)) + p.overflowRows() + int64(len(p.in)))
			return
		}
	}
}

// backingOff reports whether a failed write is still waiting out its delay.
func (p *Pipeline) backingOff() bool {
	return !p.nextTry.IsZero() && p.opts.Now().Before(p.nextTry)
}

// fold adds one queued item to the aggregator and buffers its trace.
func (p *Pipeline) fold(it item) {
	p.remember(it)
	if dropped := p.agg.add(it, p.opts.MaxTagSlices, p.opts.MaxPendingRows); dropped > 0 {
		p.tagSlicesDropped.Add(int64(dropped))
	}
	p.pendingRows.Store(int64(len(p.agg.rows)))
	if it.ev.Trace == nil {
		return
	}
	if len(p.traceBuf) >= p.opts.TraceBuffer {
		p.releaseTrace(it.ev.Trace)
		p.bodiesDropped.Add(1)
		return
	}
	p.traceBuf = append(p.traceBuf, it.ev)
}

// drainQueued folds everything already in the queue without blocking.
func (p *Pipeline) drainQueued() {
	for n := len(p.in); n > 0; n-- {
		select {
		case it := <-p.in:
			p.fold(it)
		default:
			return
		}
	}
}

// flush merges the overflow aggregator, writes the rollups (unless backing
// off and not forced), then hands buffered traces to the trace goroutine. Trace
// handling never affects the rollup result.
func (p *Pipeline) flush(ctx context.Context, force bool) error {
	p.ovMu.Lock()
	ov := p.overflow
	p.overflow = newAggregator()
	p.ovMu.Unlock()
	p.agg.merge(ov)
	p.pendingRows.Store(int64(len(p.agg.rows)))

	err := errors.Join(p.flushRollups(ctx, force), p.flushGuardHits(ctx, force))
	p.flushRecent(ctx)
	p.handOffTraces(ctx)
	return err
}

func (p *Pipeline) flushRollups(ctx context.Context, force bool) error {
	if len(p.agg.rows) == 0 {
		return nil
	}
	if !force && p.backingOff() {
		return nil
	}
	keys, rows := p.agg.build()
	err := p.write(ctx, rows)
	if err == nil {
		p.succeeded(len(rows))
		return nil
	}
	if errors.Is(err, store.ErrInvalid) {
		return p.writeRowByRow(ctx, keys, rows)
	}
	p.failed(err, len(rows))
	return err
}

func (p *Pipeline) write(ctx context.Context, rows []store.UsageRollup) error {
	wctx, cancel := context.WithTimeout(ctx, p.opts.FlushTimeout)
	defer cancel()
	return p.w.UpsertUsageRollups(wctx, rows)
}

// succeeded resets the aggregator after the whole batch is stored.
func (p *Pipeline) succeeded(rows int) {
	p.flushedEvents.Add(p.agg.events)
	p.flushedRows.Add(int64(rows))
	p.agg = newAggregator()
	p.pendingRows.Store(0)
	p.backoff = 0
	p.nextTry = time.Time{}
}

// failed keeps the aggregator, counts the error and schedules the retry. The
// store contract makes a failed batch atomic, so retrying cannot double-count.
// The log line carries the row count and the error, never a key, tag or body.
func (p *Pipeline) failed(err error, rows int) {
	p.flushErrors.Add(1)
	if p.backoff == 0 {
		p.backoff = initialBackoff
	} else {
		p.backoff = min(p.backoff*2, p.opts.MaxBackoff)
	}
	p.nextTry = p.opts.Now().Add(p.backoff)
	p.opts.Logger.Warn("usage flush failed", "error", err, "rows", rows, "retry_in", p.backoff)
}

// writeRowByRow is the fallback when the store refuses a batch as invalid: a
// malformed row would otherwise fail every retry. It drops only the rejected
// rows. A different error stops it and goes through the normal retry path with
// the unwritten rows kept.
func (p *Pipeline) writeRowByRow(ctx context.Context, keys []rowKey, rows []store.UsageRollup) error {
	rejected := 0
	done := make([]rowKey, 0, len(rows))
	for i := range rows {
		err := p.write(ctx, rows[i:i+1])
		switch {
		case err == nil:
			done = append(done, keys[i])
		case errors.Is(err, store.ErrInvalid):
			rejected++
			done = append(done, keys[i])
		default:
			p.agg.remove(done)
			p.pendingRows.Store(int64(len(p.agg.rows)))
			p.failed(err, len(p.agg.rows))
			return err
		}
	}
	p.rowsRejected.Add(int64(rejected))
	p.opts.Logger.Warn("usage rows rejected by the store; dropped", "rows", rejected)
	p.succeeded(len(rows) - rejected)
	return nil
}

// handOffTraces passes the buffered traced events to the trace goroutine. It
// never blocks: while that goroutine is behind, the events stay buffered and
// fold sheds bodies once TraceBuffer is full.
func (p *Pipeline) handOffTraces(ctx context.Context) {
	if len(p.traceBuf) == 0 || p.traces == nil {
		return
	}
	select {
	case p.traces <- traceJob{ctx: context.WithoutCancel(ctx), batch: p.traceBuf}:
		p.traceBuf = nil
	default:
	}
}

// awaitTraces hands over what is buffered and waits until it is written, or ctx
// ends. Only a forced flush waits.
func (p *Pipeline) awaitTraces(ctx context.Context) {
	if p.traces == nil {
		return
	}
	job := traceJob{ctx: ctx, batch: p.traceBuf, done: make(chan struct{})}
	select {
	case p.traces <- job:
		p.traceBuf = nil
	case <-ctx.Done():
		return
	}
	select {
	case <-job.done:
	case <-ctx.Done():
	}
}

// writeTraces is the trace goroutine. A failed write drops the batch: bodies
// are never retried and never touch counters. It ends when run closes traces.
func (p *Pipeline) writeTraces() {
	for job := range p.traces {
		if len(job.batch) > 0 {
			wctx, cancel := context.WithTimeout(job.ctx, p.opts.FlushTimeout)
			err := p.opts.Traces.WriteTraces(wctx, job.batch)
			cancel()
			if err != nil {
				p.bodiesDropped.Add(int64(len(job.batch)))
				p.opts.Logger.Warn("trace write failed; batch dropped", "error", err, "events", len(job.batch))
			}
			for _, ev := range job.batch {
				p.releaseTrace(ev.Trace)
			}
		}
		if job.done != nil {
			close(job.done)
		}
	}
}

// maybeLogSummary logs, at most once per summaryEvery, when load shedding
// moved since the last line. Prometheus export of Stats is WI-30.
func (p *Pipeline) maybeLogSummary() {
	now := p.opts.Now()
	if now.Sub(p.lastLog) < summaryEvery {
		return
	}
	s := p.Stats()
	if s.BodiesDropped == p.lastSnap.BodiesDropped &&
		s.OverflowFolded == p.lastSnap.OverflowFolded &&
		s.TagSlicesDropped == p.lastSnap.TagSlicesDropped {
		return
	}
	p.lastLog, p.lastSnap = now, s
	p.opts.Logger.Warn("usage pipeline shed load",
		"bodies_dropped", s.BodiesDropped,
		"overflow_folded", s.OverflowFolded,
		"tag_slices_dropped", s.TagSlicesDropped,
		"queue_len", len(p.in),
	)
}
