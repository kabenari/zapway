package policy

// Provider limits (WI-84): requests and tokens per minute and a dollar budget on
// a provider and on each of its credentials. They count every caller, whatever
// its policy. Counting is in memory and per process, as key limits are.

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// Kinds of a ProviderLimitError.
const (
	ProviderRPM      = "rpm"
	ProviderTPM      = "tpm"
	ProviderBudget   = "budget"
	ProviderUnpriced = "unpriced" // a budget applies and the model has no price
)

// ProviderLimitError says a provider, or every usable credential of it, cannot
// take one upstream call. It is never about the caller's own limits.
type ProviderLimitError struct {
	Kind string
	// Credential is true when the refusing limit is a credential's.
	Credential bool
	RetryAfter time.Duration // rate limits only
}

// Error implements error. It names no provider, key or amount.
func (e *ProviderLimitError) Error() string {
	return fmt.Sprintf("policy: provider %s limit reached", e.Kind)
}

// NotSent tells the router the upstream was never called.
func (e *ProviderLimitError) NotSent() bool { return true }

// providerSpendWriter persists provider spend. Every store.Store satisfies it.
type providerSpendWriter interface {
	SaveProviderSpend(ctx context.Context, rows []store.ProviderSpend) error
}

// providerState is the live count of one provider or credential.
type providerState struct {
	version uint64 // newest snapshot the configuration came from
	rpm     *bucket
	tpm     *bucket

	limit    int64 // nano-USD, 0 for no budget
	period   store.Period
	epoch    int64
	spent    int64
	reserved int64
	resetAt  time.Time
	dirty    bool
}

// providerTracker holds every providerState. One mutex guards them, as the
// budget ledger's does.
type providerTracker struct {
	mu sync.Mutex
	m  map[string]*providerState
}

// state returns the state of id, configured by l unless a newer snapshot
// already did. The caller holds the mutex.
func (t *providerTracker) state(id string, l *snapshot.Limit, version uint64, now time.Time) *providerState {
	s := t.m[id]
	if s == nil {
		if t.m == nil {
			t.m = map[string]*providerState{}
		}
		s = &providerState{}
		t.m[id] = s
	} else if version < s.version {
		s.rollover(now)
		return s
	}
	s.version = version
	set := func(b **bucket, limit int64) {
		switch {
		case limit <= 0:
			*b = nil
		case *b == nil:
			*b = newBucket(limit, now)
		default:
			(*b).configure(limit, now)
		}
	}
	set(&s.rpm, l.RPM)
	set(&s.tpm, l.TPM)
	s.limit = l.BudgetNanoUSD
	if s.limit > 0 && (s.epoch != l.BudgetEpoch || s.period != l.Period) {
		s.epoch, s.period, s.reserved = l.BudgetEpoch, l.Period, 0
		s.spent, s.resetAt, s.dirty = l.SpentNanoUSD, l.ResetAt, false
		if s.period != store.PeriodTotal && s.resetAt.IsZero() {
			s.resetAt, s.dirty = nextReset(s.period, now), true
		}
	}
	s.rollover(now)
	return s
}

func (s *providerState) rollover(now time.Time) {
	if s.limit <= 0 || s.period == store.PeriodTotal || s.resetAt.IsZero() || now.Before(s.resetAt) {
		return
	}
	s.spent, s.resetAt, s.dirty = 0, nextReset(s.period, now), true
}

// check reports why s cannot take a call of tokens costing cost, or nil. It
// takes nothing.
func (s *providerState) check(now time.Time, tokens float64, cost int64, priced bool) *ProviderLimitError {
	if s.rpm != nil {
		if wait := s.rpm.wait(now, 1); wait > 0 {
			return &ProviderLimitError{Kind: ProviderRPM, RetryAfter: retryAfter(wait)}
		}
	}
	if s.tpm != nil {
		// A call larger than the whole minute passes on a full bucket, as a
		// key's token limit does.
		if wait := s.tpm.wait(now, min(tokens, s.tpm.capacityNow())); wait > 0 {
			return &ProviderLimitError{Kind: ProviderTPM, RetryAfter: retryAfter(wait)}
		}
	}
	if s.limit > 0 {
		if !priced {
			return &ProviderLimitError{Kind: ProviderUnpriced}
		}
		// The whole estimate must fit, so calls in flight cannot pass the
		// budget by more than their estimates were wrong.
		if room := satAdd(satAdd(s.limit, -s.spent), -s.reserved); room <= 0 || cost > room {
			return &ProviderLimitError{Kind: ProviderBudget}
		}
	}
	return nil
}

// wait is how long until n tokens exist, 0 when they do now.
func (b *bucket) wait(now time.Time, n float64) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	if b.level >= n {
		return 0
	}
	if b.perNano <= 0 {
		return time.Minute
	}
	return max(time.Duration((n-b.level)/b.perNano), 1)
}

// ProviderCall is one upstream call about to be made.
type ProviderCall struct {
	Version  uint64 // of the snapshot
	Provider *snapshot.Provider
	// Estimate is what the call is expected to use (Ticket.Estimate).
	Estimate canonical.Usage
	Rates    pricing.Rates
	Unit     pricing.Unit
}

func (c ProviderCall) cost() (int64, bool) {
	if !c.Rates.PricedFor(c.Unit) {
		return 0, false
	}
	return c.Rates.Cost(c.Estimate), true
}

// credentialLimit is the limit of one credential of the call's provider.
func (c ProviderCall) credentialLimit(id string) *snapshot.Limit {
	i := slices.IndexFunc(c.Provider.Credentials, func(x snapshot.Credential) bool { return x.ID == id })
	if i < 0 {
		return nil
	}
	return c.Provider.Credentials[i].Limit
}

// ProviderFits reports why the credential cannot take the call now, or nil. It
// takes nothing and does not look at the provider's own limit.
func (a *Admitter) ProviderFits(c ProviderCall, credentialID string) *ProviderLimitError {
	l := c.credentialLimit(credentialID)
	if l == nil {
		return nil
	}
	now := a.now()
	cost, priced := c.cost()
	a.prov.mu.Lock()
	defer a.prov.mu.Unlock()
	e := a.prov.state(credentialID, l, c.Version, now).check(now, float64(c.Estimate.TotalTokens), cost, priced)
	if e != nil {
		e.Credential = true
	}
	return e
}

// ProviderHold is one upstream call's reservation against provider limits.
// Settle or Abandon once; later calls and a nil hold do nothing.
type ProviderHold struct {
	a     *Admitter
	parts [2]heldProvider
	n     int
	done  bool // touched by the request goroutine only
}

type heldProvider struct {
	s      *providerState
	epoch  int64
	tokens float64
	cost   int64
}

// HoldProvider counts one call against the provider's limits and those of
// credentialID ("" for none), all or nothing.
func (a *Admitter) HoldProvider(c ProviderCall, credentialID string) (*ProviderHold, error) {
	now := a.now()
	cost, priced := c.cost()
	tokens := float64(c.Estimate.TotalTokens)
	h := &ProviderHold{a: a}

	a.prov.mu.Lock()
	defer a.prov.mu.Unlock()
	add := func(id string, l *snapshot.Limit, credential bool) *ProviderLimitError {
		if l == nil {
			return nil
		}
		s := a.prov.state(id, l, c.Version, now)
		if e := s.check(now, tokens, cost, priced); e != nil {
			e.Credential = credential
			return e
		}
		h.parts[h.n] = heldProvider{s: s}
		h.n++
		return nil
	}
	if e := add(c.Provider.ID, c.Provider.Limit, false); e != nil {
		return nil, e
	}
	if e := add(credentialID, c.credentialLimit(credentialID), true); e != nil {
		return nil, e
	}
	for i := range h.parts[:h.n] {
		p := &h.parts[i]
		if p.s.rpm != nil {
			p.s.rpm.debit(now, 1)
		}
		if p.s.tpm != nil {
			p.tokens = min(tokens, p.s.tpm.capacityNow())
			p.s.tpm.debit(now, p.tokens)
		}
		if p.s.limit > 0 {
			p.epoch, p.cost = p.s.epoch, cost
			p.s.reserved = satAdd(p.s.reserved, cost)
		}
	}
	return h, nil
}

// Settle charges what the call really used.
func (h *ProviderHold) Settle(tokens int, cost int64) { h.end(float64(max(tokens, 0)), max(cost, 0)) }

// Abandon ends a call that reported no usage: tokens and money are refunded,
// the request still counts.
func (h *ProviderHold) Abandon() { h.end(0, 0) }

func (h *ProviderHold) end(tokens float64, cost int64) {
	if h == nil || h.done {
		return
	}
	h.done = true
	now := h.a.now()
	h.a.prov.mu.Lock()
	defer h.a.prov.mu.Unlock()
	for _, p := range h.parts[:h.n] {
		if p.s.tpm != nil {
			switch {
			case tokens < p.tokens:
				p.s.tpm.give(now, p.tokens-tokens)
			case tokens > p.tokens:
				p.s.tpm.debit(now, tokens-p.tokens)
			}
		}
		// A reservation on a replaced budget is gone with it.
		if p.s.limit > 0 && p.s.epoch == p.epoch {
			p.s.reserved = max(p.s.reserved-p.cost, 0)
			p.s.rollover(now)
			if cost > 0 {
				p.s.spent, p.s.dirty = satAdd(p.s.spent, cost), true
			}
		}
	}
}

// ProviderUsage is how much of a provider's or credential's limits is used.
type ProviderUsage struct {
	Requests, Tokens int64 // in the current minute
	SpentNanoUSD     int64
	ResetAt          time.Time // of the budget; zero for none or total
	// Full names the limit that is used up now: "", "rpm", "tpm" or "budget".
	Full string
}

// ProviderUsage reads the live usage against l, the stored limit of the
// provider or credential id. It changes nothing.
func (a *Admitter) ProviderUsage(id string, l *snapshot.Limit) ProviderUsage {
	now := a.now()
	a.prov.mu.Lock()
	defer a.prov.mu.Unlock()
	s := a.prov.m[id]
	// used is what of limit is taken in s's bucket b.
	used := func(b *bucket, limit int64) (n int64, full bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.refill(now)
		level := min(b.level+float64(limit)-b.capacity, float64(limit))
		return int64(max(float64(limit)-level, 0) + 0.5), level < 1
	}
	var u ProviderUsage
	if l.BudgetNanoUSD > 0 {
		u.SpentNanoUSD, u.ResetAt = l.SpentNanoUSD, l.ResetAt
		if s != nil && s.epoch == l.BudgetEpoch {
			u.SpentNanoUSD, u.ResetAt = s.spent, s.resetAt
		}
		if l.Period != store.PeriodTotal && !u.ResetAt.IsZero() && !now.Before(u.ResetAt) {
			u.SpentNanoUSD, u.ResetAt = 0, nextReset(l.Period, now)
		}
		if u.SpentNanoUSD >= l.BudgetNanoUSD {
			u.Full = ProviderBudget
		}
	}
	if s == nil {
		return u
	}
	var full bool
	if l.TPM > 0 && s.tpm != nil {
		if u.Tokens, full = used(s.tpm, l.TPM); full {
			u.Full = ProviderTPM
		}
	}
	if l.RPM > 0 && s.rpm != nil {
		if u.Requests, full = used(s.rpm, l.RPM); full {
			u.Full = ProviderRPM
		}
	}
	return u
}

// flushProviders writes the provider spend that changed. The caller holds
// flushMu.
func (a *Admitter) flushProviders(ctx context.Context) error {
	w, ok := a.writer.(providerSpendWriter)
	if !ok {
		return nil
	}
	a.prov.mu.Lock()
	var rows []store.ProviderSpend
	var states []*providerState
	for id, s := range a.prov.m {
		if s.dirty {
			s.dirty = false
			rows = append(rows, store.ProviderSpend{ScopeID: id, Epoch: s.epoch, SpentNanoUSD: s.spent, ResetAt: s.resetAt})
			states = append(states, s)
		}
	}
	a.prov.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	if err := w.SaveProviderSpend(ctx, rows); err != nil {
		a.prov.mu.Lock()
		for _, s := range states {
			s.dirty = true
		}
		a.prov.mu.Unlock()
		a.flushErrors.Add(1)
		a.log.Warn("provider spend flush failed", "error", err.Error(), "budgets", len(rows))
		return fmt.Errorf("flush provider spend: %w", err)
	}
	return nil
}
