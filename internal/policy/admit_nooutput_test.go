package policy

import (
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func TestAdmitNoOutputReservesInputOnly(t *testing.T) {
	// Price is 1 nano per token and the default output reservation is 4096.
	// A 1000 balance covers 100 input tokens but not 100 + 4096.
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 0, time.Time{})
	h.rebuild(t)

	chat := h.req(h.soloK, strictEff(), 1200, 0)
	if _, err := h.adm.Admit(chat); err == nil {
		t.Fatal("a request without NoOutput must not fit: the default output is reserved")
	}
	// 100 input tokens: the same request without NoOutput is clamped or
	// rejected by the 4096-token default reservation.
	withOut := h.req(h.soloK, strictEff(), 100, 0)
	tk0, err := h.adm.Admit(withOut)
	if err == nil {
		if tk0.ClampedOutput() == 0 {
			t.Fatal("without NoOutput the default output reservation should have been clamped")
		}
		tk0.Release()
	}

	embed := h.req(h.soloK, strictEff(), 100, 0)
	embed.NoOutput = true
	tk, err := h.adm.Admit(embed)
	if err != nil {
		t.Fatalf("NoOutput request that fits by input cost was rejected: %v", err)
	}
	if got := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly).Reserved; got != 100 {
		t.Errorf("reserved = %d, want the input cost 100 only", got)
	}
	tk.Settle(100, 100)
}

func TestAdmitNoOutputStrictNeverClamps(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 0, time.Time{})
	h.rebuild(t)

	fits := h.req(h.soloK, strictEff(), 500, 5000) // a stray RequestedOutput is ignored
	fits.NoOutput = true
	tk, err := h.adm.Admit(fits)
	if err != nil {
		t.Fatal(err)
	}
	if got := tk.ClampedOutput(); got != 0 {
		t.Errorf("ClampedOutput = %d, want 0", got)
	}
	tk.Release()

	tooBig := h.req(h.soloK, strictEff(), 2000, 0)
	tooBig.NoOutput = true
	_, err = h.adm.Admit(tooBig)
	qe := asQuota(t, err)
	if qe.Kind != QuotaBudget || qe.Strict {
		t.Errorf("err = %+v, want a plain (non-strict) budget error", qe)
	}
	if qe.Scope != store.ScopeKey || qe.Period != store.PeriodMonthly {
		t.Errorf("scope/period = %s/%s, want key/monthly", qe.Scope, qe.Period)
	}
}

func TestAdmitNoOutputTPMTakesInputTokens(t *testing.T) {
	h := newHarness(t, nil)
	eff := limitsEff(0, 1000)

	r := h.req(h.soloK, eff, 600, 0)
	r.NoOutput = true
	tk, err := h.adm.Admit(r)
	if err != nil {
		t.Fatal(err)
	}
	// Only the 600 input tokens were taken, so 400 remain; a default output
	// reservation would have been capped at the whole bucket.
	small := h.req(h.soloK, eff, 400, 0)
	small.NoOutput = true
	if _, err := h.adm.Admit(small); err != nil {
		t.Fatalf("the remaining 400 tokens should admit a 400-token embed: %v", err)
	}
	tk.Release()
}
