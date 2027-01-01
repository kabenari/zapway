package telemetry

import (
	"context"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// GuardrailWriter stores guardrail hit counts. It is optional: a RollupWriter
// that also implements it gets them.
type GuardrailWriter interface {
	AddGuardrailHits(ctx context.Context, hits []store.GuardrailHit) error
	DeleteGuardrailHitsBefore(ctx context.Context, t time.Time) error
}

const (
	guardHitRetention = 90 * 24 * time.Hour
	guardPruneEvery   = 24 * time.Hour
	guardRetryEvery   = 10 * time.Second
	maxGuardHitRows   = 20_000 // counts waiting to be written
)

// GuardrailHit is one request that a named guardrail matched. It has no field
// that can hold text.
type GuardrailHit struct {
	GuardrailID string
	Direction   string // "input" or "output"
	Verdict     string // "blocked", "redacted" or "audit"
}

// guardHitKey is one row of guardrail counts; hour is unix seconds.
type guardHitKey struct {
	id, direction, verdict string
	hour                   int64
}

// CountGuardrail counts one request for each hit. It only adds to a map in
// memory, which the writer flushes with the rollups.
func (p *Pipeline) CountGuardrail(hits []GuardrailHit) {
	hour := p.opts.Now().Truncate(time.Hour).Unix()
	p.guardMu.Lock()
	defer p.guardMu.Unlock()
	for _, h := range hits {
		p.addGuardHit(guardHitKey{h.GuardrailID, h.Direction, h.Verdict, hour}, 1)
	}
}

// addGuardHit needs guardMu.
func (p *Pipeline) addGuardHit(k guardHitKey, n int64) {
	if _, ok := p.guardHits[k]; !ok && len(p.guardHits) >= maxGuardHitRows {
		return
	}
	if p.guardHits == nil {
		p.guardHits = map[guardHitKey]int64{}
	}
	p.guardHits[k] += n
}

// flushGuardHits writes the counts and, once a day, removes old ones. A failed
// write keeps the counts for a later try. Only the writer goroutine calls it.
func (p *Pipeline) flushGuardHits(ctx context.Context, force bool) error {
	if p.guardW == nil {
		return nil
	}
	now := p.opts.Now()
	if !force && (p.backingOff() || now.Before(p.guardRetry)) {
		return nil
	}
	p.guardMu.Lock()
	counts := p.guardHits
	p.guardHits = nil
	p.guardMu.Unlock()

	wctx, cancel := context.WithTimeout(ctx, p.opts.FlushTimeout)
	defer cancel()
	if len(counts) > 0 {
		rows := make([]store.GuardrailHit, 0, len(counts))
		for k, n := range counts {
			rows = append(rows, store.GuardrailHit{GuardrailID: k.id, Hour: time.Unix(k.hour, 0).UTC(),
				Direction: k.direction, Verdict: k.verdict, Requests: n})
		}
		if err := p.guardW.AddGuardrailHits(wctx, rows); err != nil {
			p.guardMu.Lock()
			for k, n := range counts {
				p.addGuardHit(k, n)
			}
			p.guardMu.Unlock()
			p.guardRetry = now.Add(guardRetryEvery)
			p.opts.Logger.Warn("guardrail counts not saved", "error", err, "rows", len(rows))
			return err
		}
	}
	if now.Sub(p.guardPruned) >= guardPruneEvery {
		p.guardPruned = now
		if err := p.guardW.DeleteGuardrailHitsBefore(wctx, now.Add(-guardHitRetention)); err != nil {
			p.opts.Logger.Warn("old guardrail counts not removed", "error", err)
		}
	}
	return nil
}
