package policy

import (
	"math"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

func TestBudgetUse(t *testing.T) {
	sa := func(h *harness, t *testing.T) (string, *snapshot.Key) {
		a, err := h.f.st.CreateServiceAccount(t.Context(), store.ServiceAccount{OrgID: h.f.orgID, TeamID: h.teamK.TeamID, Name: "bot"})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID, nil
	}
	for name, setup := range map[string]func(h *harness, t *testing.T) (scope store.ScopeType, id string){
		"key":  func(h *harness, _ *testing.T) (store.ScopeType, string) { return store.ScopeKey, h.f.teamKeyID },
		"team": func(h *harness, _ *testing.T) (store.ScopeType, string) { return store.ScopeTeam, h.teamK.TeamID },
		"service account": func(h *harness, t *testing.T) (store.ScopeType, string) {
			id, _ := sa(h, t)
			return store.ScopeServiceAccount, id
		},
		"shared": func(h *harness, t *testing.T) (store.ScopeType, string) {
			return store.ScopeShared, h.shared(t, nil, 1000, h.f.teamKeyID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			scope, id := setup(h, t)
			h.f.setBudget(t, scope, id, store.PeriodMonthly, 1000, 0, h.clk.Now().AddDate(0, 1, 0))
			h.rebuild(t)
			k := *h.teamK
			if scope == store.ScopeServiceAccount {
				k.ServiceAccountID = id
			}
			if got := h.adm.BudgetUse(h.snap, &k); got != 0 {
				t.Fatalf("before any spend = %v", got)
			}
			tk, err := h.adm.Admit(h.req(&k, Merge(), 400, 400))
			if err != nil {
				t.Fatal(err)
			}
			if got := h.adm.BudgetUse(h.snap, &k); got != 0 {
				t.Errorf("a reservation is not spend: %v", got)
			}
			tk.Settle(800, 800)
			if got := h.adm.BudgetUse(h.snap, &k); math.Abs(got-80) > 1e-9 {
				t.Errorf("use = %v, want 80", got)
			}
			h.clk.Advance(40 * 24 * 3600e9) // the period ends
			if got := h.adm.BudgetUse(h.snap, &k); got != 0 {
				t.Errorf("after the reset = %v", got)
			}
		})
	}
}

// The org budget is not the caller's own, and stored spend counts before the
// ledger has the entry.
func TestBudgetUseScopes(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodTotal, 10, 10, h.clk.Now())
	h.f.setBudget(t, store.ScopeKey, h.f.teamKeyID, store.PeriodTotal, 200, 100, h.clk.Now())
	h.rebuild(t)
	if got := h.adm.BudgetUse(h.snap, h.teamK); got != 50 {
		t.Errorf("use = %v, want 50", got)
	}
}

func TestProviderRoom(t *testing.T) {
	clk := newClock()
	a := NewAdmitter(AdmitterOptions{Now: clk.Now})
	room := func(p *snapshot.Provider) (float64, bool) { return a.ProviderRoom(p) }
	if _, known := room(&snapshot.Provider{ID: "p0"}); known {
		t.Error("room of a provider without limits is known")
	}
	p := &snapshot.Provider{ID: "p1", Limited: true, Limit: &snapshot.Limit{RPM: 10, TPM: 1000},
		Credentials: []snapshot.Credential{{ID: "c1", Limit: &snapshot.Limit{RPM: 2}}, {ID: "c2", Limit: &snapshot.Limit{RPM: 4}}}}
	if r, known := room(p); !known || r != 1 {
		t.Fatalf("unused = %v %v", r, known)
	}
	call := ProviderCall{Version: 1, Provider: p, Estimate: canonical.Usage{TotalTokens: 300}, Rates: onePerToken}
	hold := func(cred string) *ProviderHold {
		t.Helper()
		h, err := a.HoldProvider(call, cred)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	// One call in flight: tokens 70%, requests 90%, the best key 100%.
	hold("c1")
	if r, _ := room(p); math.Abs(r-0.7) > 1e-9 {
		t.Errorf("after one call = %v, want 0.7", r)
	}
	// Both keys used: the best of them, c2 at 3 of 4, is not the lowest.
	hold("c2")
	if r, _ := room(p); math.Abs(r-0.4) > 1e-9 {
		t.Errorf("after two calls = %v, want 0.4 (tokens)", r)
	}
	// A key without limits takes the keys out of it.
	q := &snapshot.Provider{ID: "p2", Limited: true, Credentials: []snapshot.Credential{{ID: "c3", Limit: &snapshot.Limit{RPM: 1}}, {ID: "c4"}}}
	if _, known := room(q); known {
		t.Error("one key without limits must leave the room unknown")
	}
	// Budget share left, reservations included.
	b := &snapshot.Provider{ID: "p3", Limited: true, Limit: &snapshot.Limit{BudgetNanoUSD: 1000, Period: store.PeriodTotal, SpentNanoUSD: 500, BudgetEpoch: 1}}
	call.Provider, call.Estimate = b, canonical.Usage{PromptTokens: 200, TotalTokens: 200}
	hold("")
	if r, _ := room(b); math.Abs(r-0.3) > 1e-9 {
		t.Errorf("budget room = %v, want 0.3", r)
	}
}
