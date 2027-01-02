package telemetry

import (
	"context"
	"strings"

	"github.com/zapway/zapway/internal/store"
)

// RecentWriter keeps the newest requests of each key. It is optional: a
// RollupWriter that also implements it gets them.
type RecentWriter interface {
	SaveRecentRequests(ctx context.Context, rows []store.RecentRequest, keep int) error
}

const (
	recentPerKey = 100  // rows kept for each key
	recentBuffer = 2048 // rows waiting to be written; the oldest go first
)

// remember buffers the metadata of a request made with a key. Only the writer
// goroutine calls it. An event folded on the overflow path is counted but not
// listed.
func (p *Pipeline) remember(it item) {
	ev := it.ev
	if p.recentW == nil || ev.KeyID == "" {
		return
	}
	if len(p.recent) >= recentBuffer {
		p.recent = p.recent[1:]
	}
	var tags map[string]string
	for _, t := range it.tags {
		k, v, _ := strings.Cut(t, "=")
		if tags == nil {
			tags = map[string]string{}
		}
		tags[k] = v
	}
	p.recent = append(p.recent, store.RecentRequest{
		TraceID: ev.TraceID, OrgID: ev.OrgID, KeyID: ev.KeyID, UserID: ev.UserID, TeamID: ev.TeamID, TS: ev.Time.UTC(),
		Provider: ev.ProviderSlug, Model: ev.Model, Status: rollupStatus(ev), Outcome: string(ev.Outcome),
		ErrorKind: ev.ErrorKind, Stream: ev.Stream, InputTokens: clampNonNeg(ev.Usage.PromptTokens),
		OutputTokens: clampNonNeg(ev.Usage.CompletionTokens), CachedTokens: clampNonNeg(ev.Usage.CachedTokens),
		CostNanoUSD: clampNonNeg64(ev.CostNanoUSD), LatencyMs: max(ev.Latency.Milliseconds(), 0), Tags: tags, RouteReason: ev.RouteReason,
	})
}

// flushRecent writes the buffered rows. A failed write drops them: the list is
// a convenience and the counters are in the rollups.
func (p *Pipeline) flushRecent(ctx context.Context) {
	if len(p.recent) == 0 || p.backingOff() {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, p.opts.FlushTimeout)
	defer cancel()
	if err := p.recentW.SaveRecentRequests(wctx, p.recent, recentPerKey); err != nil {
		p.opts.Logger.Warn("recent requests not saved", "error", err, "rows", len(p.recent))
	}
	p.recent = nil
}
