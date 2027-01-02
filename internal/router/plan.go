package router

import (
	"errors"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
)

// Via says how a request found its route.
type Via string

// Via values.
const (
	ViaSlug  Via = "slug"
	ViaAlias Via = "alias"
	ViaKey   Via = "key"
)

// Reason is why a leaf cannot serve a request.
type Reason string

// Reason values.
const (
	ReasonNone          Reason = ""
	ReasonDenied        Reason = "denied"                 // policy deny (D5)
	ReasonNotFound      Reason = "not_found"              // unknown, disabled or other-org model or provider
	ReasonUnsupported   Reason = "unsupported_capability" // provider lacks chat, or stream for a stream request
	ReasonMisconfigured Reason = "misconfigured"          // provider build or Init failed
	// ReasonIncompatibleSurface: the target would need translation and the
	// request cannot be translated (D1).
	ReasonIncompatibleSurface Reason = "incompatible_surface"
	ReasonCircuitOpen         Reason = "circuit_open" // Health.Allow said no (execute time)
	ReasonNoMatch             Reason = "no_match"     // no condition matched and the config has no default targets
	// ReasonBudgetSpent: the budget limited to the leaf's provider cannot take
	// the request.
	ReasonBudgetSpent Reason = "budget_exhausted"
	ReasonUnavailable Reason = "unavailable" // several different reasons
)

// Denier is satisfied by *policy.Effective.
type Denier interface{ TargetDenied(slug string) bool }

// Input is the per-request data Resolve needs. It holds no body text.
type Input struct {
	Tags   map[string]string // parsed x-gw-metadata
	Stream bool
	Deny   Denier // nil: nothing is denied
	// Check reports a static reason a leaf cannot serve this request, or
	// ReasonNone. The data plane supplies it (provider build and capabilities),
	// so the router does not import pkg/provider. nil: every leaf passes.
	Check func(*Leaf) Reason
	// Saver decides for a headroom config with a saver model; nil: no saver.
	Saver Saver
	// Smart narrows a smart plan to these targets; nil: its default only.
	Smart *SmartPick
	// Direct routes the request by its slug alone, past the key's config and
	// any alias: a label call is never routed.
	Direct bool
}

// Saver decides, per request, whether a saver model replaces the targets.
type Saver interface {
	// Saves reports whether the caller's budget use has reached atPercent and
	// the caller may use the saver model l. It reads memory only.
	Saves(atPercent int, l *Leaf) bool
}

// Leaf is one concrete target bound to the snapshot. Model and Provider are nil
// when the slug does not resolve. Treat it as read-only.
type Leaf struct {
	Slug     string
	Model    *snapshot.Model
	Provider *snapshot.Provider
}

// rnode is a plan node: a usable leaf, or a group of usable children.
type rnode struct {
	n     *node
	leaf  *Leaf
	kids  []*rnode
	saver bool // a headroom group narrowed to its saver model
	// target is the index of a smart group's kid in its config.
	target int
}

// Plan is the resolved route for one request: a tree of usable leaves. It is
// built per request from the cached, compiled config.
type Plan struct {
	attemptTimeout time.Duration // see SetAttemptTimeout
	via            Via
	configID       string
	matched        int
	idle           time.Duration
	total          time.Duration
	cache          Cache
	root           *rnode
	leaves         []*Leaf
	headroom       bool
}

// Headroom reports whether the plan picks by headroom anywhere.
func (p *Plan) Headroom() bool { return p.headroom }

// Via reports how the route was found.
func (p *Plan) Via() Via { return p.via }

// ConfigID is the routing config's ID, or "" for ViaSlug.
func (p *Plan) ConfigID() string { return p.configID }

// Matched is the index of the matching condition, or -1 for none.
func (p *Plan) Matched() int { return p.matched }

// Leaves returns the usable leaves in tree order, one per slug. Read-only.
func (p *Plan) Leaves() []*Leaf { return p.leaves }

// Servable returns the leaves Run can actually pick, one per slug: Leaves
// without the targets a loadbalance or roundrobin group turned off with weight 0.
func (p *Plan) Servable() []*Leaf {
	out := make([]*Leaf, 0, len(p.leaves))
	seen := make(map[string]bool, len(p.leaves))
	var walk func(n *rnode)
	walk = func(n *rnode) {
		if n.leaf != nil {
			if !seen[n.leaf.Slug] {
				seen[n.leaf.Slug] = true
				out = append(out, n.leaf)
			}
			return
		}
		for _, k := range n.kids {
			if !weighted(n.n.mode) || k.n.weight > 0 {
				walk(k)
			}
		}
	}
	walk(p.root)
	return out
}

// Pin returns p narrowed to the one target slug on the provider providerID,
// with that target's retry and timeout settings. There is nothing to fall back
// to. ok is false when p cannot serve with it.
func (p *Plan) Pin(slug, providerID string) (*Plan, bool) {
	var find func(n *rnode) *rnode
	find = func(n *rnode) *rnode {
		if n.leaf != nil {
			if n.leaf.Slug == slug && n.leaf.Provider.ID == providerID {
				return n
			}
			return nil
		}
		for _, k := range n.kids {
			if weighted(n.n.mode) && k.n.weight <= 0 {
				continue
			}
			if f := find(k); f != nil {
				return f
			}
		}
		return nil
	}
	leaf := find(p.root)
	if leaf == nil {
		return nil, false
	}
	out := *p
	out.root, out.leaves = leaf, []*Leaf{leaf.leaf}
	return &out, true
}

// SetAttemptTimeout replaces the router's default per-attempt timeout for this
// plan. A timeout the config sets still wins.
func (p *Plan) SetAttemptTimeout(d time.Duration) { p.attemptTimeout = d }

// Cache is the config's response cache setting; off for ViaSlug.
func (p *Plan) Cache() Cache { return p.cache }

// IdleTimeout is the maximum gap between stream events, or 0 for none.
func (p *Plan) IdleTimeout() time.Duration { return p.idle }

// NoTargetError means no target can serve the request. Primary is the single
// reason when every skipped leaf shares one, else ReasonUnavailable.
type NoTargetError struct {
	Via     Via
	Primary Reason
	Counts  map[Reason]int
}

// ErrNoTarget is matched by errors.Is for a *NoTargetError.
var ErrNoTarget = errors.New("router: no target")

// Error names counts only, never slugs or tags.
func (e *NoTargetError) Error() string {
	return fmt.Sprintf("router: no target (%s, %d skipped)", e.Primary, total(e.Counts))
}

// Is reports target == ErrNoTarget.
func (e *NoTargetError) Is(target error) bool { return target == ErrNoTarget }

func total(m map[Reason]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func newNoTarget(via Via, counts map[Reason]int) *NoTargetError {
	e := &NoTargetError{Via: via, Primary: ReasonUnavailable, Counts: counts}
	if len(counts) == 1 {
		for r := range counts {
			e.Primary = r
		}
	}
	return e
}

// planBuilder prunes a bound config tree down to the usable leaves of one
// request.
type planBuilder struct {
	in       Input
	health   Health
	headroom bool
	strict   bool // inside a smart group
	counts   map[Reason]int
	seen     map[string]struct{}
	leaves   []*Leaf
}

func (b *planBuilder) skip(r Reason) {
	if b.counts == nil {
		b.counts = map[Reason]int{}
	}
	b.counts[r]++
}

func (b *planBuilder) build(n *bnode) *rnode {
	if n.leaf != nil {
		l := n.leaf
		reason := ReasonNone
		switch {
		case l.Model == nil || l.Provider == nil:
			reason = ReasonNotFound
		case b.denied(l.Slug):
			reason = ReasonDenied
		case b.in.Check != nil:
			reason = b.in.Check(l)
		}
		if reason != ReasonNone {
			b.skip(reason)
			return nil
		}
		if _, dup := b.seen[l.Slug]; !dup {
			if b.seen == nil {
				b.seen = map[string]struct{}{}
			}
			b.seen[l.Slug] = struct{}{}
			b.leaves = append(b.leaves, l)
		}
		return &rnode{n: n.n, leaf: l}
	}
	if n.n.mode == strategySmart {
		return b.smartNode(n)
	}
	out := &rnode{n: n.n}
	if n.n.mode == strategyHeadroom {
		b.headroom = true
		if b.saves(n) {
			out.saver, out.kids = true, []*rnode{b.build(n.saver)}
			return out
		}
	}
	for _, k := range n.kids {
		if r := b.build(k); r != nil {
			out.kids = append(out.kids, r)
		}
	}
	if len(out.kids) == 0 {
		return nil
	}
	return out
}

// saves reports whether the headroom group n is narrowed to its saver model:
// the model resolves, nothing rules it out, its circuit is closed and the
// caller's budget use asks for it. Otherwise the normal targets are used.
func (b *planBuilder) saves(n *bnode) bool {
	if n.saver == nil || b.in.Saver == nil {
		return false
	}
	l := n.saver.leaf
	return l.Model != nil && l.Provider != nil &&
		(b.in.Deny == nil || !b.in.Deny.TargetDenied(l.Slug)) &&
		(b.in.Check == nil || b.in.Check(l) == ReasonNone) &&
		b.health.Allow(l) && b.in.Saver.Saves(n.n.saver.atPercent, l)
}

// singleNode is the shared policy of a synthetic single-leaf plan.
var singleNode = &node{mode: strategySingle, weight: 1, retry: retryPolicy{backoff: backoffNone}}

// Resolve turns a request into a Plan. The first hit wins: the key's own
// config, then an alias named by requested, then requested as a provider/model
// slug. It reads only snap. A *NoTargetError means no target can serve; an
// error wrapping ErrInvalidConfig means a stored config is unusable.
func (r *Router) Resolve(snap *snapshot.Snapshot, key *snapshot.Key, requested string, in Input) (*Plan, error) {
	if key.ConfigID != "" && !in.Direct {
		row, ok := snap.Config(key.ConfigID)
		if !ok || row.OrgID != key.OrgID {
			return nil, fmt.Errorf("key config %s: %w", key.ConfigID, &ConfigError{Reason: "config not found for this org"})
		}
		return r.fromConfig(snap, row, ViaKey, requested, in)
	}
	if a, ok := snap.Alias(key.OrgID, requested); ok && !in.Direct {
		row, ok := snap.Config(a.ConfigID)
		if !ok || row.OrgID != key.OrgID {
			return nil, fmt.Errorf("alias config %s: %w", a.ConfigID, &ConfigError{Reason: "config not found for this org"})
		}
		return r.fromConfig(snap, row, ViaAlias, requested, in)
	}
	m, p, ok := snap.Model(key.OrgID, requested)
	if !ok {
		return nil, newNoTarget(ViaSlug, map[Reason]int{ReasonNotFound: 1})
	}
	b := planBuilder{in: in}
	l := &Leaf{Slug: requested, Model: m, Provider: p}
	root := b.build(&bnode{n: singleNode, leaf: l})
	if root == nil {
		return nil, newNoTarget(ViaSlug, b.counts)
	}
	return &Plan{via: ViaSlug, matched: -1, root: root, leaves: b.leaves}, nil
}

func (r *Router) fromConfig(snap *snapshot.Snapshot, row *snapshot.Config, via Via, requested string, in Input) (*Plan, error) {
	c, err := r.cacheFor(snap).get(r, snap, row)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", row.ID, err)
	}
	root, matched := c.match(reqView{tags: in.Tags, model: requested, stream: in.Stream})
	if root == nil {
		return nil, newNoTarget(via, map[Reason]int{ReasonNoMatch: 1})
	}
	b := planBuilder{in: in, health: r.health}
	rt := b.build(root)
	if rt == nil {
		return nil, newNoTarget(via, b.counts)
	}
	return &Plan{
		via: via, configID: row.ID, matched: matched,
		idle: c.cfg.idle, total: c.cfg.total, cache: c.cfg.cache, root: rt, leaves: b.leaves,
		headroom: b.headroom,
	}, nil
}
