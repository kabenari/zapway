package policy

import (
	"errors"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func TestLedgerSeedFromSnapshot(t *testing.T) {
	h := newHarness(t, nil)
	reset := h.clk.Now().Add(time.Hour)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1_000_000, 4_000, reset)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily, 1_000_000, 5, time.Time{})
	h.rebuild(t)

	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	m := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly)
	if m.Spent != 4_000 || !m.ResetAt.Equal(reset) || m.Reserved != 20 {
		t.Errorf("monthly = %+v, want spent 4000, reset %v, reserved 20", m, reset)
	}
	d := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily)
	if want := time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC); !d.ResetAt.Equal(want) {
		t.Errorf("daily resetAt = %v, want %v (next boundary for a zero seed)", d.ResetAt, want)
	}
	if !h.adm.dirtyFor(store.ScopeKey, h.soloK.ID, store.PeriodDaily) {
		t.Error("an entry given a new resetAt must be dirty")
	}
	if h.adm.dirtyFor(store.ScopeKey, h.soloK.ID, store.PeriodMonthly) {
		t.Error("an entry seeded unchanged must not be dirty")
	}
	tk.Release()
}

// dirtyFor reports an entry's dirty flag, for tests.
func (a *Admitter) dirtyFor(scope store.ScopeType, id string, p store.Period) bool {
	a.led.mu.Lock()
	defer a.led.mu.Unlock()
	for _, e := range a.led.byScope[ledgerKey{scope, id}] {
		if e.period == p {
			return e.dirty
		}
	}
	return false
}

func TestLedgerSeededPastResetRollsForward(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodDaily, 1_000, 900, h.clk.Now().Add(-time.Hour))
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer tk.Release()
	s := h.state(t, store.ScopeOrg, h.f.orgID, store.PeriodDaily)
	if s.Spent != 0 || !s.ResetAt.Equal(time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("state = %+v, want spent 0 and reset at the next midnight", s)
	}
}

func TestLedgerLazyReset(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily, 10_000, 0, time.Time{})
	h.rebuild(t)

	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	if err != nil {
		t.Fatal(err)
	}
	tk.Settle(100, 100)
	if s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily); s.Spent != 100 {
		t.Fatalf("spent = %d, want 100", s.Spent)
	}

	h.clk.Advance(13 * time.Hour) // past midnight UTC
	tk, err = h.adm.Admit(h.req(h.soloK, Merge(), 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily)
	if s.Spent != 0 || !s.ResetAt.Equal(time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after the boundary: %+v, want spent 0 and reset 2026-06-17", s)
	}
	tk.Release()
}

func TestLedgerReservationAcrossResetLandsInNewPeriod(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily, 10_000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	if err != nil {
		t.Fatal(err)
	}
	h.clk.Advance(13 * time.Hour)
	tk.Settle(100, 100)
	s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily)
	if s.Spent != 100 || s.Reserved != 0 {
		t.Errorf("state = %+v, want spent 100 (new period) and reserved 0", s)
	}
}

func TestLedgerReconcileKeepsLiveSpentAndTakesNewLimit(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1_000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 100, 100))
	if err != nil {
		t.Fatal(err)
	}
	tk.Settle(200, 200)

	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 5_000, 0, time.Time{})
	h.rebuild(t)
	tk, err = h.adm.Admit(h.req(h.soloK, Merge(), 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer tk.Release()
	s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly)
	if s.Limit != 5_000 || s.Spent != 200 {
		t.Errorf("state = %+v, want limit 5000 and spent 200 carried over", s)
	}
}

func TestLedgerReconcileDropsDeletedBudget(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1_000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.f.st.DeleteBudget(t.Context(), store.ScopeKey, h.soloK.ID, store.PeriodMonthly); err != nil {
		t.Fatal(err)
	}
	h.rebuild(t)
	tk2, err := h.adm.Admit(h.req(h.soloK, Merge(), 10, 10))
	if err != nil {
		t.Fatalf("a deleted budget must stop blocking: %v", err)
	}
	if _, ok := h.adm.BudgetState(store.ScopeKey, h.soloK.ID, store.PeriodMonthly); ok {
		t.Error("deleted budget still in the ledger")
	}
	tk.Settle(20, 20) // settles into the orphan without a panic
	tk2.Release()
}

func TestLedgerOlderSnapshotIgnored(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1_000, 0, time.Time{})
	h.rebuild(t)
	older := h.snap
	olderKey := h.soloK

	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 9_000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	tk.Release()

	// A request that began before the publish still holds the older snapshot.
	r := h.req(olderKey, Merge(), 1, 1)
	r.Snap = older
	tk, err = h.adm.Admit(r)
	if err != nil {
		t.Fatal(err)
	}
	tk.Release()
	if s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly); s.Limit != 9_000 {
		t.Errorf("limit = %d, want 9000: an older snapshot rewound the ledger", s.Limit)
	}
}

func TestQuotaErrorIs(t *testing.T) {
	rate := &QuotaError{Kind: QuotaRPM}
	bud := &QuotaError{Kind: QuotaBudget, Scope: store.ScopeKey, Period: store.PeriodDaily}
	if !errors.Is(rate, ErrRateLimited) || errors.Is(rate, ErrBudgetExhausted) {
		t.Error("rpm must map to ErrRateLimited only")
	}
	if !errors.Is(bud, ErrBudgetExhausted) || errors.Is(bud, ErrRateLimited) {
		t.Error("budget must map to ErrBudgetExhausted only")
	}
	if !errors.Is(&QuotaError{Kind: QuotaTPM}, ErrRateLimited) {
		t.Error("tpm must map to ErrRateLimited")
	}
}
