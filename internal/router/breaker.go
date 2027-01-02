package router

import (
	"cmp"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

const (
	// breakerFailures within breakerWindow, with no success between them, open a
	// circuit.
	breakerFailures = 5
	breakerWindow   = time.Minute
	// breakerOpen is how long an open circuit is skipped, and the least time
	// between two probes of it.
	breakerOpen = defaultRest
)

// BreakerOptions configure a Breaker. Zero values mean the default.
type BreakerOptions struct {
	Now    func() time.Time // default time.Now
	Logger *slog.Logger     // default: discard
}

// Breaker is the circuit breaker behind the Health seam. A deployment that
// keeps failing is skipped; after a while one request at a time is let through
// as a probe, and its success closes the circuit. There are no background
// probes, so a probe costs no more than the request it serves. The state is per
// process and survives snapshot rebuilds. It is safe for concurrent use.
type Breaker struct {
	now func() time.Time
	log *slog.Logger

	mu sync.Mutex
	// circuits holds only deployments with recent failures.
	circuits map[deployment]*circuit
	// answered is when each provider last answered, for Down.
	answered map[string]time.Time
}

type circuit struct {
	failures int
	first    time.Time // of the failures counted
	// probeAt is zero while the circuit is closed; otherwise the earliest time
	// of the next probe.
	probeAt time.Time
	// openedAt, orgID, provider and model describe an open circuit for Down.
	openedAt               time.Time
	orgID, provider, model string
}

var _ Health = (*Breaker)(nil)

// NewBreaker returns a Breaker with every circuit closed.
func NewBreaker(o BreakerOptions) *Breaker {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Breaker{now: o.Now, log: o.Logger, circuits: map[deployment]*circuit{}, answered: map[string]time.Time{}}
}

// Allow implements Health. It claims nothing.
func (b *Breaker) Allow(l *Leaf) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.circuits[deploymentOf(l)]
	return c == nil || !b.now().Before(c.probeAt)
}

// Admit implements Health. On an open circuit that is due for a probe it lets
// exactly one caller through.
func (b *Breaker) Admit(l *Leaf) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.circuits[deploymentOf(l)]
	if c == nil || c.probeAt.IsZero() {
		return true
	}
	now := b.now()
	if now.Before(c.probeAt) {
		return false
	}
	// A probe that never reports (the client left) frees the slot by time.
	c.probeAt = now.Add(breakerOpen)
	return true
}

// Report implements Health. A bad_request says nothing about the target, and a
// rate limit is handled by the credential pool and deployment resting, so
// neither counts as a failure. A rate limit from a probe closes the circuit,
// because the target answers.
func (b *Breaker) Report(l *Leaf, err error) {
	kind := gwerr.KindOf(err)
	if kind == gwerr.KindBadRequest {
		return
	}
	d := deploymentOf(l)

	b.mu.Lock()
	c := b.circuits[d]
	open := c != nil && !c.probeAt.IsZero()
	if err == nil {
		b.answered[d.providerID] = b.now()
	}
	if err == nil || kind == gwerr.KindQuota {
		if err == nil || open {
			delete(b.circuits, d)
		}
		b.mu.Unlock()
		if open {
			b.log.Info("circuit closed", "target", l.Slug)
		}
		return
	}
	now := b.now()
	if c == nil || (!open && now.Sub(c.first) > breakerWindow) {
		c = &circuit{first: now}
		b.circuits[d] = c
	}
	c.failures++
	opened := !open && c.failures >= breakerFailures
	if open || opened {
		c.probeAt = now.Add(breakerOpen)
	}
	if opened {
		c.openedAt, c.orgID, c.provider, c.model = now, l.Provider.OrgID, l.Provider.Slug, l.Model.UpstreamID
	}
	b.mu.Unlock()
	if opened {
		b.log.Warn("circuit opened", "target", l.Slug, "kind", string(kind))
	}
}

// DownProvider is a provider with open circuits that has not answered since the
// latest of them opened.
type DownProvider struct {
	OrgID, ProviderID, Slug string
	Models                  []string // upstream ids with an open circuit, sorted
	Since                   time.Time
}

// Down lists the providers that look down to this process. It only reads.
func (b *Breaker) Down() []DownProvider {
	b.mu.Lock()
	defer b.mu.Unlock()
	byID := map[string]*DownProvider{}
	latest := map[string]time.Time{}
	for d, c := range b.circuits {
		if c.probeAt.IsZero() {
			continue
		}
		p := byID[d.providerID]
		if p == nil {
			p = &DownProvider{OrgID: c.orgID, ProviderID: d.providerID, Slug: c.provider, Since: c.openedAt}
			byID[d.providerID] = p
		}
		p.Models = append(p.Models, c.model)
		if c.openedAt.Before(p.Since) {
			p.Since = c.openedAt
		}
		if c.openedAt.After(latest[d.providerID]) {
			latest[d.providerID] = c.openedAt
		}
	}
	var out []DownProvider
	for id, p := range byID {
		if !b.answered[id].After(latest[id]) {
			slices.Sort(p.Models)
			out = append(out, *p)
		}
	}
	slices.SortFunc(out, func(a, b DownProvider) int { return cmp.Compare(a.ProviderID, b.ProviderID) })
	return out
}
