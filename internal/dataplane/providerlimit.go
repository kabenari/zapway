package dataplane

// Provider limits (WI-84): each upstream attempt is counted against the limits
// of its provider and of the credential it is sent with. Everything is in
// memory.

import (
	"context"
	"errors"
	"net/http"

	"github.com/zapway/zapway/internal/credpool"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/gwerr"
)

// limited wraps attempt with the provider limits. A provider without any goes
// straight through. choice is the attempt's own credential choice, or nil when
// it keeps none; its Pin, when set, is the only credential that may be used.
func (c *call) limited(snap *snapshot.Snapshot, choice *credpool.Choice, attempt router.AttemptFunc) router.AttemptFunc {
	var pinned string
	if choice != nil {
		pinned = choice.Pin
	} else {
		choice = &credpool.Choice{}
	}
	return func(ctx context.Context, l *router.Leaf) error {
		choice.Pin = pinned
		if !l.Provider.Limited {
			return attempt(ctx, l)
		}
		hold, cred, err := c.holdProvider(ctx, snap, l, pinned)
		if err != nil {
			c.ev.ProviderSlug, c.ev.Model = l.Provider.Slug, l.Model.Name
			c.ri.provider, c.ri.model = l.Provider.Slug, l.Model.Name
			return err
		}
		choice.Pin = cred
		if err := attempt(credpool.WithChoice(ctx, choice), l); err != nil {
			hold.Abandon()
			return err
		}
		c.providerHold = hold
		return nil
	}
}

// holdProvider picks a credential with room, by the pool's rotation, and takes
// the reservation. The error is a quota *gwerr.Error over a
// *policy.ProviderLimitError.
func (c *call) holdProvider(ctx context.Context, snap *snapshot.Snapshot, l *router.Leaf, pinned string) (*policy.ProviderHold, string, error) {
	rates, _ := c.h.pricing.Resolve(l.Provider.Type, l.Model.UpstreamID, l.Model.Pricing)
	pc := policy.ProviderCall{Version: snap.Version(), Provider: l.Provider, Estimate: c.ticket.Estimate(), Rates: rates, Unit: c.unit}
	refused := func(e error) (*policy.ProviderHold, string, error) {
		ge := &gwerr.Error{Kind: gwerr.KindQuota, Status: http.StatusTooManyRequests, Err: e}
		var pe *policy.ProviderLimitError
		if errors.As(e, &pe) {
			ge.RetryAfter = pe.RetryAfter
		}
		return nil, "", ge
	}
	pool := c.h.targets.get(snap, l.Provider).pool
	if pinned != "" || pool == nil || len(l.Provider.Credentials) == 0 {
		hold, err := c.h.adm.HoldProvider(pc, pinned)
		if err != nil {
			return refused(err)
		}
		return hold, pinned, nil
	}
	// full holds the refusal of each credential left out, the soonest to free
	// up winning.
	var full *policy.ProviderLimitError
	lost := map[string]bool{}
	note := func(e *policy.ProviderLimitError) {
		if full == nil || e.RetryAfter > 0 && (full.RetryAfter == 0 || e.RetryAfter < full.RetryAfter) {
			full = e
		}
	}
	for {
		id, ok := pool.Select(ctx, func(id string) bool {
			if lost[id] {
				return false
			}
			e := c.h.adm.ProviderFits(pc, id)
			if e != nil {
				note(e)
			}
			return e == nil
		})
		if !ok {
			if full == nil {
				return nil, "", ctx.Err() // only a cancelled context gets here
			}
			return refused(full)
		}
		hold, err := c.h.adm.HoldProvider(pc, id)
		if err == nil {
			return hold, id, nil
		}
		var pe *policy.ProviderLimitError
		if !errors.As(err, &pe) || !pe.Credential {
			return refused(err) // the provider itself is full
		}
		lost[id] = true // another request took its room first
		note(pe)
	}
}

// providerLimitError is the client error for a provider limit. It is not the
// caller's limit, so it never counts as one.
func providerLimitError(e *policy.ProviderLimitError) apiError {
	if e.Kind == policy.ProviderUnpriced {
		return apiError{Status: http.StatusForbidden, Type: typePermission, Code: "model_unpriced",
			Message: "The provider has a budget and the model has no price, so the request cannot be sent."}
	}
	return apiError{Status: http.StatusTooManyRequests, Type: typeRateLimit, Code: "provider_limit_exceeded",
		Message: "The limits set on this provider are reached.", RetryAfter: e.RetryAfter}
}
