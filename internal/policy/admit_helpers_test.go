package policy

import (
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// fakeClock is a manually advanced clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)} // a Monday
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// onePerToken prices one nano-USD per token for input and output alike, so a
// reservation costs exactly in+out.
var onePerToken = pricing.NewRates(1_000_000, 1_000_000)

func (f *fixture) setBudget(t testing.TB, scope store.ScopeType, id string, period store.Period, limit, spent int64, reset time.Time) {
	t.Helper()
	if _, err := f.st.UpsertBudget(t.Context(), store.Budget{ScopeType: scope, ScopeID: id, Period: period, LimitNanoUSD: limit, SpentNanoUSD: spent, ResetAt: reset}); err != nil {
		t.Fatalf("UpsertBudget: %v", err)
	}
}

// harness bundles a fixture, a clock, an admitter and the current snapshot.
type harness struct {
	f     *fixture
	clk   *fakeClock
	adm   *Admitter
	snap  *snapshot.Snapshot
	teamK *snapshot.Key // under team and org
	soloK *snapshot.Key // under org only
}

func newHarness(t *testing.T, w SpendWriter) *harness {
	t.Helper()
	h := &harness{f: newFixture(t), clk: newClock()}
	h.adm = NewAdmitter(AdmitterOptions{Now: h.clk.Now, Writer: w})
	h.rebuild(t)
	return h
}

func (h *harness) rebuild(t *testing.T) {
	t.Helper()
	h.snap = h.f.build(t)
	h.teamK = key(t, h.snap, h.f.teamKeyHash)
	h.soloK = key(t, h.snap, h.f.noTeamKeyHash)
}

// req builds a request priced at one nano-USD per token.
func (h *harness) req(k *snapshot.Key, eff *Effective, in, out int) AdmitRequest {
	return AdmitRequest{Snap: h.snap, Key: k, Eff: eff, Rates: []pricing.Rates{onePerToken}, InputTokens: in, RequestedOutput: out}
}

func (h *harness) state(t *testing.T, scope store.ScopeType, id string, p store.Period) BudgetState {
	t.Helper()
	s, ok := h.adm.BudgetState(scope, id, p)
	if !ok {
		t.Fatalf("no ledger entry for %s %s %s", scope, id, p)
	}
	return s
}

func strictEff() *Effective {
	return Merge(ScopedBody{Scope: store.ScopeOrg, Body: Body{BudgetEnforcement: "strict"}})
}

func limitsEff(rpm, tpm int64) *Effective {
	return Merge(ScopedBody{Scope: store.ScopeKey, Body: Body{RateLimits: &RateLimits{RPM: &rpm, TPM: &tpm}}})
}
