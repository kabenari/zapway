package policy

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/guardrails"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// ErrInvalidPolicy marks a stored policy body that cannot be parsed. Resolve
// fails closed with it instead of ignoring the bad scope.
var ErrInvalidPolicy = errors.New("policy: invalid policy body")

// Engine resolves the effective policy for keys. It caches one Effective per
// key per snapshot, so a request does one atomic load and one map lookup.
type Engine struct{ cur atomic.Pointer[cache] }

// NewEngine returns an empty Engine.
func NewEngine() *Engine { return &Engine{} }

type entry struct {
	eff *Effective
	err error
}

// cache holds the resolved policies of one snapshot.
type cache struct {
	snap *snapshot.Snapshot
	m    sync.Map // *snapshot.Key -> entry
	// guards holds the parsed rules of each named guardrail used so far.
	guards sync.Map // id -> guardEntry
	// parses counts Parse calls, for tests.
	parses atomic.Int64
}

// Resolve returns the effective policy for key in snap: org policy, then team
// policy (when key.TeamID != ""), then the service account's, then key policy. Scopes with no row are
// skipped. The rules of the named guardrails aimed at the org, the key's limit
// policy, its team or the key are added to theirs. A body that fails Parse makes Resolve return an error wrapping
// ErrInvalidPolicy that names the scope type and ID (never the body); the
// failure is cached too, so a broken row costs one parse per snapshot. It reads
// only snap and never the store.
func (e *Engine) Resolve(snap *snapshot.Snapshot, key *snapshot.Key) (*Effective, error) {
	c := e.cacheFor(snap)
	if v, ok := c.m.Load(key); ok {
		ent := v.(entry)
		return ent.eff, ent.err
	}
	eff, err := resolve(c, snap, key)
	v, _ := c.m.LoadOrStore(key, entry{eff, err})
	ent := v.(entry)
	return ent.eff, ent.err
}

// ResolveUncached is Resolve for a key that is not part of the snapshot, such
// as a playground identity built per request. Nothing is kept, so the cache
// cannot grow with the number of requests.
func (e *Engine) ResolveUncached(snap *snapshot.Snapshot, key *snapshot.Key) (*Effective, error) {
	return resolve(&cache{snap: snap}, snap, key)
}

// cacheFor returns the cache for snap. A newer snapshot replaces the current
// cache; an older one (a request that began before a publish) gets a
// throwaway cache and never moves the shared one backwards.
func (e *Engine) cacheFor(snap *snapshot.Snapshot) *cache {
	for {
		cur := e.cur.Load()
		if cur != nil && cur.snap == snap {
			return cur
		}
		if cur != nil && snap.Version() < cur.snap.Version() {
			return &cache{snap: snap}
		}
		next := &cache{snap: snap}
		if e.cur.CompareAndSwap(cur, next) {
			return next
		}
	}
}

type scopeRef struct {
	scope store.ScopeType
	id    string
}

func resolve(c *cache, snap *snapshot.Snapshot, key *snapshot.Key) (*Effective, error) {
	scopes := make([]scopeRef, 0, 4)
	scopes = append(scopes, scopeRef{store.ScopeOrg, key.OrgID})
	if key.TeamID != "" {
		scopes = append(scopes, scopeRef{store.ScopeTeam, key.TeamID})
	}
	if key.ServiceAccountID != "" {
		scopes = append(scopes, scopeRef{store.ScopeServiceAccount, key.ServiceAccountID})
	}
	scopes = append(scopes, scopeRef{store.ScopeKey, key.ID})

	bodies := make([]ScopedBody, 0, len(scopes))
	complete := false
	for _, s := range scopes {
		p, ok := snap.Policy(s.scope, s.id)
		if !ok {
			continue
		}
		c.parses.Add(1)
		b, err := Parse(p.Body)
		if err != nil {
			return nil, fmt.Errorf("resolve %s policy %s: %w: %w", s.scope, s.id, ErrInvalidPolicy, err)
		}
		bodies = append(bodies, ScopedBody{Scope: s.scope, ID: s.id, Body: b})
		if s.scope == store.ScopeKey {
			complete = completeKey(snap, key, b)
		}
	}
	named, checks, err := c.guardrails(snap, key)
	if err != nil {
		return nil, err
	}
	eff := merge(named, bodies)
	eff.addChecks(checks)
	eff.complete = complete
	return eff, nil
}

type guardEntry struct {
	rules []guardrails.Rule
	err   error
}

// guardrails are the rules of the named guardrails that reach key, each marked
// with its guardrail, and their outside checks. A stored list that cannot be
// parsed is an error, as a bad policy is.
func (c *cache) guardrails(snap *snapshot.Snapshot, key *snapshot.Key) ([]guardrails.Rule, []guardcheck.Spec, error) {
	var out []guardrails.Rule
	var checks []guardcheck.Spec
	for _, g := range snap.KeyGuardrails(key) {
		if g.Invalid {
			return nil, nil, fmt.Errorf("resolve guardrail %s: %w: unreadable check", g.ID, ErrInvalidPolicy)
		}
		if g.Check != nil {
			checks = append(checks, *g.Check)
			continue
		}
		v, ok := c.guards.Load(g.ID)
		if !ok {
			rules, err := guardrails.Parse(g.Rules)
			for i := range rules {
				rules[i].Guardrail = g.ID
				rules[i].ID = "guardrail/" + g.ID + "#" + strconv.Itoa(i)
			}
			v, _ = c.guards.LoadOrStore(g.ID, guardEntry{rules, err})
		}
		e := v.(guardEntry)
		if e.err != nil {
			return nil, nil, fmt.Errorf("resolve guardrail %s: %w: %w", g.ID, ErrInvalidPolicy, e.err)
		}
		out = append(out, e.rules...)
	}
	return out, checks, nil
}

// completeKey reports whether the key's own policy states every limit.
func completeKey(snap *snapshot.Snapshot, key *snapshot.Key, b Body) bool {
	if b.Allow == nil || b.RateLimits == nil || b.RateLimits.RPM == nil || b.RateLimits.TPM == nil {
		return false
	}
	if (b.UnlimitedBudget != nil && *b.UnlimitedBudget) || len(snap.Budgets(store.ScopeKey, key.ID)) > 0 {
		return true
	}
	// A budget limited to one provider leaves the others unbounded, so only one
	// that counts every call states the key's budget.
	return slices.ContainsFunc(snap.SharedBudgets(key.ID), func(sb *snapshot.SharedBudget) bool {
		return sb.ProviderID == "" && len(snap.Budgets(store.ScopeShared, sb.ID)) > 0
	})
}
