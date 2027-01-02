package dataplane

// Headroom routing (WI-86): what a request tells the router, and what it
// records about the pick. Everything is in memory.

import (
	"context"

	"github.com/zapway/zapway/internal/headroom"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
)

// routeInput is what every surface resolves its plan with.
func (c *call) routeInput(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, tags map[string]string,
	stream bool, check func(*router.Leaf) router.Reason) router.Input {
	c.saver = saverState{c: c, snap: snap, key: key, eff: eff}
	return router.Input{Tags: tags, Stream: stream, Deny: eff, Check: check, Saver: &c.saver,
		Direct: c.source == SourceRequestTypes}
}

// saverState answers router.Saver for one request. The first answer stands, so
// routing again after admission cannot move to a model that was not priced.
type saverState struct {
	c    *call
	snap *snapshot.Snapshot
	key  *snapshot.Key
	eff  *policy.Effective

	slug  string
	at    int
	saves bool
}

// Saves implements router.Saver: the key's own lists permit the model, it has a
// price (a budget refuses a model without one), and the budget use is at or
// over the share.
func (s *saverState) Saves(atPercent int, l *router.Leaf) bool {
	if s.slug == l.Slug && s.at == atPercent {
		return s.saves
	}
	s.slug, s.at = l.Slug, atPercent
	rates, _ := s.c.h.pricing.Resolve(l.Provider.Type, l.Model.UpstreamID, l.Model.Pricing)
	s.saves = s.eff.CheckRequested(l.Slug) == nil && rates.PricedFor(s.c.unit) &&
		s.c.h.adm.BudgetUse(s.snap, s.key) >= float64(atPercent)
	return s.saves
}

// watched lets the reply headers of a headroom plan's calls be read. Other
// plans go straight through.
func (c *call) watched(plan *router.Plan, attempt router.AttemptFunc) router.AttemptFunc {
	if !plan.Headroom() {
		return attempt
	}
	return func(ctx context.Context, l *router.Leaf) error {
		return attempt(headroom.Watch(ctx, l.Provider.ID, l.Model.UpstreamID), l)
	}
}

// routed records how a run went, and tells the caller why a headroom config
// picked as it did.
func (c *call) routed(res *router.Result) {
	c.ev.Attempts, c.ev.Fallbacks = res.Attempts, res.Fallbacks
	c.ri.attempts, c.ri.fallbacks = res.Attempts, res.Fallbacks
	c.ev.RouteReason = res.RouteReason
	if res.RouteReason != "" {
		c.w.Header().Set(headerRouteReason, res.RouteReason)
	}
}
