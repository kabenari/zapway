package policy

import (
	"math"
	"slices"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// budgetEntry is the live state of one budget (scope, id, period). The ledger
// mutex guards every field.
type budgetEntry struct {
	scope    store.ScopeType
	id       string
	period   store.Period
	limit    int64     // nano-USD
	spent    int64     // settled
	reserved int64     // in flight
	resetAt  time.Time // zero for PeriodTotal
	dirty    bool      // spent or resetAt changed since the last flush
	refused  bool      // refused a request or a provider this period
}

// avail is the balance before any new request: limit - spent - reserved.
func (e *budgetEntry) avail() int64 {
	return satAdd(satAdd(e.limit, -e.spent), -e.reserved)
}

// rollover applies the lazy period reset: once now reaches resetAt, spent
// restarts at 0 and resetAt moves to the next boundary. Reservations in
// flight stay in reserved; their actual cost lands in the new period.
func (e *budgetEntry) rollover(now time.Time) {
	if e.period == store.PeriodTotal || e.resetAt.IsZero() || now.Before(e.resetAt) {
		return
	}
	e.spent = 0
	e.resetAt = nextReset(e.period, now)
	e.dirty = true
	e.refused = false
}

type ledgerKey struct {
	scope store.ScopeType
	id    string
}

// ledger is the in-memory budget state. One mutex covers every entry: the
// critical sections are a few map lookups and integer math, far below the
// provider call that follows (plan Risks 12).
type ledger struct {
	mu      sync.Mutex
	byScope map[ledgerKey][]*budgetEntry
	synced  map[ledgerKey]uint64 // snapshot version each scope was last reconciled from
}

func newLedger() *ledger {
	return &ledger{byScope: map[ledgerKey][]*budgetEntry{}, synced: map[ledgerKey]uint64{}}
}

// periodRank orders entries inside a scope: daily, weekly, monthly, total.
func periodRank(p store.Period) int {
	switch p {
	case store.PeriodDaily:
		return 0
	case store.PeriodWeekly:
		return 1
	case store.PeriodMonthly:
		return 2
	}
	return 3
}

// scopeEntries returns the entries of one scope, reconciled with snap when snap
// is newer than the last reconcile of that scope. A request on an older
// snapshot never rewinds the ledger. The caller holds l.mu.
//
// Reconciling per scope, driven by the request, means there is no OnPublish
// wiring and the ledger needs no way to enumerate a snapshot's budgets.
func (l *ledger) scopeEntries(snap *snapshot.Snapshot, k ledgerKey, now time.Time) []*budgetEntry {
	if v := snap.Version(); v > l.synced[k] {
		l.reconcile(k, snap.Budgets(k.scope, k.id), now)
		l.synced[k] = v
	}
	return l.byScope[k]
}

// reconcile makes the scope's entries match budgets. An existing entry (same
// period) keeps its live spent and reserved and takes the new limit. A new
// entry is seeded from the stored spend. An entry whose budget disappeared is
// dropped; a ticket still holding it settles harmlessly into the orphan.
func (l *ledger) reconcile(k ledgerKey, budgets []snapshot.Budget, now time.Time) {
	old := l.byScope[k]
	next := make([]*budgetEntry, 0, len(budgets))
	for _, b := range budgets {
		var e *budgetEntry
		if i := slices.IndexFunc(old, func(o *budgetEntry) bool { return o.period == b.Period }); i >= 0 {
			e = old[i]
			e.limit = b.LimitNanoUSD
		} else {
			e = &budgetEntry{scope: k.scope, id: k.id, period: b.Period, limit: b.LimitNanoUSD, spent: b.SpentNanoUSD}
			if b.Period != store.PeriodTotal {
				e.resetAt = b.ResetAt
				switch {
				case e.resetAt.IsZero():
					e.resetAt = nextReset(b.Period, now)
					e.dirty = true
				case !now.Before(e.resetAt):
					e.spent = 0
					e.resetAt = nextReset(b.Period, now)
					e.dirty = true
				}
			}
		}
		next = append(next, e)
	}
	slices.SortStableFunc(next, func(a, b *budgetEntry) int { return periodRank(a.period) - periodRank(b.period) })
	if len(next) == 0 {
		delete(l.byScope, k)
		return
	}
	l.byScope[k] = next
}

// nextReset returns the next UTC calendar boundary after now: 00:00 of the
// next day, of the next Monday, or of the 1st of the next month. PeriodTotal
// never resets and returns the zero time.
func nextReset(p store.Period, now time.Time) time.Time {
	t := now.UTC()
	y, m, d := t.Date()
	switch p {
	case store.PeriodDaily:
		return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
	case store.PeriodWeekly:
		delta := (8 - int(t.Weekday())) % 7 // days until Monday
		if delta == 0 {
			delta = 7
		}
		return time.Date(y, m, d+delta, 0, 0, 0, 0, time.UTC)
	case store.PeriodMonthly:
		return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Time{}
}

// satAdd adds b to a, saturating at the int64 limits.
func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

// satMul multiplies two non-negative values, saturating at math.MaxInt64.
func satMul(a, b int64) int64 {
	if a > 0 && b > math.MaxInt64/a {
		return math.MaxInt64
	}
	return a * b
}

// BudgetState is a read-only view of one live budget, for tests, alerts
// (WI-38) and analytics (WI-23).
type BudgetState struct {
	Limit, Spent, Reserved int64 // nano-USD
	ResetAt                time.Time
}

// BudgetRef names one budget in one period.
type BudgetRef struct {
	Scope   store.ScopeType
	ID      string
	Period  store.Period
	ResetAt time.Time // zero for PeriodTotal
}

// Refused lists the budgets that, in their current period, refused a request or
// took their provider out of a route. Alerts read it: strict enforcement
// refuses before spend can reach the limit. It never waits on the store.
func (a *Admitter) Refused() []BudgetRef {
	now := a.now()
	a.led.mu.Lock()
	defer a.led.mu.Unlock()
	var out []BudgetRef
	for _, es := range a.led.byScope {
		for _, e := range es {
			if e.refused && (e.resetAt.IsZero() || now.Before(e.resetAt)) {
				out = append(out, BudgetRef{Scope: e.scope, ID: e.id, Period: e.period, ResetAt: e.resetAt})
			}
		}
	}
	return out
}

// BudgetState returns the live state of one budget. ok is false when the
// ledger holds no such budget (it is created by the first Admit that sees it).
func (a *Admitter) BudgetState(scope store.ScopeType, id string, period store.Period) (BudgetState, bool) {
	a.led.mu.Lock()
	defer a.led.mu.Unlock()
	for _, e := range a.led.byScope[ledgerKey{scope, id}] {
		if e.period == period {
			return BudgetState{Limit: e.limit, Spent: e.spent, Reserved: e.reserved, ResetAt: e.resetAt}, true
		}
	}
	return BudgetState{}, false
}
