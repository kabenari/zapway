package policy

// Read-only views headroom routing picks by (WI-86). They read memory only and
// take nothing.

import (
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// ProviderRoom is the share of p's provider limits still free, 0 to 1: the
// lowest of its own requests, tokens and budget shares, and of the best of its
// credentials'. Calls in flight count. known is false when no limit applies.
func (a *Admitter) ProviderRoom(p *snapshot.Provider) (room float64, known bool) {
	if !p.Limited {
		return 1, false
	}
	now := a.now()
	room = 1
	if p.Limit != nil {
		room, known = a.limitRoom(p.ID, p.Limit, now)
		if !known {
			room = 1
		}
	}
	// A credential without limits can take any call, so the credentials then
	// hold nothing back.
	best, limited := 0.0, len(p.Credentials) > 0
	for i := range p.Credentials {
		c := &p.Credentials[i]
		if c.Limit == nil {
			limited = false
			break
		}
		r, ok := a.limitRoom(c.ID, c.Limit, now)
		if !ok {
			limited = false
			break
		}
		best = max(best, r)
	}
	if limited {
		room, known = min(room, best), true
	}
	return room, known
}

// limitRoom is the lowest share left of the limits l of one provider or
// credential. known is false when l sets none.
func (a *Admitter) limitRoom(id string, l *snapshot.Limit, now time.Time) (float64, bool) {
	// Copy what the tracker holds, then read the buckets outside its lock.
	var rpm, tpm *bucket
	spent, reserved, resetAt := l.SpentNanoUSD, int64(0), l.ResetAt
	a.prov.mu.Lock()
	if s := a.prov.m[id]; s != nil {
		rpm, tpm = s.rpm, s.tpm
		if s.epoch == l.BudgetEpoch {
			spent, reserved, resetAt = s.spent, s.reserved, s.resetAt
		}
	}
	a.prov.mu.Unlock()

	room, known := 1.0, false
	// A bucket that does not exist yet is full.
	share := func(b *bucket, limit int64) {
		if limit <= 0 {
			return
		}
		known = true
		if b == nil {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.refill(now)
		level := min(b.level+float64(limit)-b.capacity, float64(limit))
		room = min(room, max(level, 0)/float64(limit))
	}
	share(rpm, l.RPM)
	share(tpm, l.TPM)
	if l.BudgetNanoUSD > 0 {
		known = true
		if l.Period != store.PeriodTotal && !resetAt.IsZero() && !now.Before(resetAt) {
			spent = 0
		}
		left := satAdd(satAdd(l.BudgetNanoUSD, -spent), -reserved)
		room = min(room, max(float64(left), 0)/float64(l.BudgetNanoUSD))
	}
	return room, known
}

// BudgetUse is the highest spent share, in percent, among the budgets of the
// key, its service account, its team and its shared budgets: 0 with none.
// Reservations in flight are not spend.
func (a *Admitter) BudgetUse(snap *snapshot.Snapshot, key *snapshot.Key) float64 {
	now := a.now()
	type scope struct {
		k       ledgerKey
		budgets []snapshot.Budget
	}
	var scopes []scope
	add := func(t store.ScopeType, id string) {
		if id == "" {
			return
		}
		if b := snap.Budgets(t, id); len(b) > 0 {
			scopes = append(scopes, scope{ledgerKey{t, id}, b})
		}
	}
	add(store.ScopeKey, key.ID)
	add(store.ScopeServiceAccount, key.ServiceAccountID)
	add(store.ScopeTeam, key.TeamID)
	for _, b := range snap.SharedBudgets(key.ID) {
		add(store.ScopeShared, b.ID)
	}
	if len(scopes) == 0 {
		return 0
	}
	use := 0.0
	a.led.mu.Lock()
	defer a.led.mu.Unlock()
	for _, s := range scopes {
		for _, b := range s.budgets {
			spent, resetAt := b.SpentNanoUSD, b.ResetAt
			for _, e := range a.led.byScope[s.k] {
				if e.period == b.Period {
					spent, resetAt = e.spent, e.resetAt
					break
				}
			}
			switch {
			case b.Period != store.PeriodTotal && !resetAt.IsZero() && !now.Before(resetAt):
			case b.LimitNanoUSD <= 0:
				use = max(use, 100)
			default:
				use = max(use, float64(spent)/float64(b.LimitNanoUSD)*100)
			}
		}
	}
	return use
}
