package policy

import (
	"errors"
	"slices"
	"testing"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// shared creates a shared budget of limit nano-USD, optionally limited to a
// provider, and attaches it to the keys.
func (h *harness) shared(t *testing.T, providerID *string, limit int64, keyIDs ...string) string {
	t.Helper()
	ctx := t.Context()
	b, err := h.f.st.CreateSharedBudget(ctx, store.SharedBudget{OrgID: h.f.orgID, Name: store.NewID("n"), ProviderID: providerID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.f.st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeShared, ScopeID: b.ID, Period: store.PeriodMonthly, LimitNanoUSD: limit}); err != nil {
		t.Fatal(err)
	}
	for _, id := range keyIDs {
		if err := h.f.st.SetKeySharedBudgets(ctx, id, []string{b.ID}); err != nil {
			t.Fatal(err)
		}
	}
	return b.ID
}

func (h *harness) provider(t *testing.T, slug string) string {
	t.Helper()
	p, err := h.f.st.CreateProvider(t.Context(), store.Provider{OrgID: h.f.orgID, Slug: slug, Type: "openai-compatible", Name: slug, BaseURL: "https://" + slug + ".test", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// TestTenKeysCannotOverspendASharedBudget is WI-54's concurrency proof: the D3
// bound holds for one budget drawn on by ten keys.
func TestTenKeysCannotOverspendASharedBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		eff       *Effective
		wantAdmit int
	}{
		{"strict", strictEff(), (concL - 1) / concR},
		{"soft", Merge(), (concL + concR - 1) / concR},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			var ids, hashes []string
			for range 10 {
				k, err := h.f.st.CreateVirtualKey(t.Context(), store.VirtualKey{OrgID: h.f.orgID, Name: "k", KeyHash: store.NewID("h"), KeyPrefix: "p"})
				if err != nil {
					t.Fatal(err)
				}
				ids, hashes = append(ids, k.ID), append(hashes, k.KeyHash)
			}
			budget := h.shared(t, nil, concL, ids...)
			h.rebuild(t)
			keys := make([]*snapshot.Key, 0, len(hashes))
			for _, hash := range hashes {
				keys = append(keys, key(t, h.snap, hash))
			}

			tickets, rejected := wave(h, keys, tc.eff, concN, nil)
			if len(tickets) != tc.wantAdmit || rejected != int64(concN-tc.wantAdmit) {
				t.Fatalf("admitted %d rejected %d, want %d admitted", len(tickets), rejected, tc.wantAdmit)
			}
			settleAll(tickets, concR)
			st := h.state(t, store.ScopeShared, budget, store.PeriodMonthly)
			if st.Reserved != 0 || st.Spent != int64(tc.wantAdmit)*concR || st.Spent > concL+concR {
				t.Errorf("state = %+v, limit %d", st, int64(concL))
			}
			_, err := h.adm.Admit(h.req(keys[0], tc.eff, concInput, concOut))
			if qe := asQuota(t, err); qe.Scope != store.ScopeShared {
				t.Errorf("scope = %s, want shared", qe.Scope)
			}
		})
	}
}

func TestProviderBudgetIsChargedOnlyForItsProvider(t *testing.T) {
	h := newHarness(t, nil)
	a, b := h.provider(t, "a"), h.provider(t, "b")
	budget := h.shared(t, &a, 100, h.soloK.ID)
	h.rebuild(t)

	req := h.req(h.soloK, Merge(), 10, 10)
	req.Rates, req.Providers = []pricing.Rates{onePerToken, onePerToken}, []string{a, b}
	serve := func(provider string) *Ticket {
		t.Helper()
		tk, err := h.adm.Admit(req)
		if err != nil {
			t.Fatal(err)
		}
		tk.Served(provider)
		tk.Settle(20, 60)
		return tk
	}
	serve(b)
	if st := h.state(t, store.ScopeShared, budget, store.PeriodMonthly); st.Spent != 0 || st.Reserved != 0 {
		t.Fatalf("a call by b charged a's budget: %+v", st)
	}
	serve(a)
	serve(a)
	if st := h.state(t, store.ScopeShared, budget, store.PeriodMonthly); st.Spent != 120 {
		t.Fatalf("spent = %d, want 120", st.Spent)
	}
	if got := serve(b).SpentProviders(); !slices.Equal(got, []string{a}) {
		t.Errorf("SpentProviders = %v, want a", got)
	}
	req.Rates, req.Providers = req.Rates[:1], []string{a}
	if _, err := h.adm.Admit(req); !errors.Is(err, ErrBudgetExhausted) {
		t.Errorf("err = %v, want budget exhausted with no target left", err)
	}
}

func TestSharedBudgetSpendSurvivesRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.adm = NewAdmitter(AdmitterOptions{Now: h.clk.Now, Writer: h.f.st})
	budget := h.shared(t, nil, 50, h.soloK.ID)
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	tk.Settle(20, 60)
	if err := h.adm.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	h.adm = NewAdmitter(AdmitterOptions{Now: h.clk.Now, Writer: h.f.st})
	h.rebuild(t)
	if _, err := h.adm.Admit(h.req(h.soloK, Merge(), 10, 10)); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("err = %v, want the stored spend to still count", err)
	}
	if st := h.state(t, store.ScopeShared, budget, store.PeriodMonthly); st.Spent != 60 {
		t.Errorf("spent = %d, want 60", st.Spent)
	}
}
