package policy

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

func asQuota(t *testing.T, err error) *QuotaError {
	t.Helper()
	var qe *QuotaError
	if !errors.As(err, &qe) {
		t.Fatalf("err = %v, want *QuotaError", err)
	}
	return qe
}

func TestAdmitRPM(t *testing.T) {
	h := newHarness(t, nil)
	eff := limitsEff(3, 0)
	for i := range 3 {
		if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	_, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1))
	qe := asQuota(t, err)
	if qe.Kind != QuotaRPM || qe.RetryAfter < time.Second || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %+v, want QuotaRPM with RetryAfter >= 1s", qe)
	}
	h.clk.Advance(21 * time.Second) // 3/min refills one token per 20s
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); err != nil {
		t.Fatalf("after refill: %v", err)
	}
	if st := h.adm.Stats(); st.Admitted != 4 || st.RejectedRate != 1 {
		t.Errorf("stats = %+v", st)
	}
}

func TestAdmitRPMIsPerKey(t *testing.T) {
	h := newHarness(t, nil)
	eff := limitsEff(1, 0)
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.adm.Admit(h.req(h.teamK, eff, 1, 1)); err != nil {
		t.Fatalf("a second key must have its own bucket: %v", err)
	}
}

func TestAdmitTPMReserveAndSettle(t *testing.T) {
	h := newHarness(t, nil)
	eff := limitsEff(0, 1000)

	tk, err := h.adm.Admit(h.req(h.soloK, eff, 300, 400)) // reserves 700
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 300, 400)); asQuota(t, err).Kind != QuotaTPM {
		t.Fatalf("second 700-token request should not fit in the remaining 300: %v", err)
	}
	tk.Settle(100, 0) // far fewer tokens than reserved: 600 come back
	tk2, err := h.adm.Admit(h.req(h.soloK, eff, 300, 400))
	if err != nil {
		t.Fatalf("refund not visible to the next request: %v", err)
	}
	tk2.Settle(2000, 0) // overrun: 1300 over the 700 taken, debited
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); asQuota(t, err).Kind != QuotaTPM {
		t.Fatalf("a TPM overrun must debit: %v", err)
	}
}

func TestAdmitTPMRequestLargerThanBucketTakesWholeBucket(t *testing.T) {
	h := newHarness(t, nil)
	eff := limitsEff(0, 1000)
	tk, err := h.adm.Admit(h.req(h.soloK, eff, 5000, 5000))
	if err != nil {
		t.Fatalf("a request larger than the bucket must still be admitted when full: %v", err)
	}
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); asQuota(t, err).Kind != QuotaTPM {
		t.Fatal("the oversize request must have taken the whole bucket")
	}
	tk.Release()
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); err != nil {
		t.Fatalf("release must refund the bucket: %v", err)
	}
}

func TestAdmitRejectionRefundsRateTokens(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 0, 0, time.Time{}) // blocks everything
	h.rebuild(t)
	eff := limitsEff(1, 1000)
	for range 3 {
		_, err := h.adm.Admit(h.req(h.soloK, eff, 10, 10))
		if qe := asQuota(t, err); qe.Kind != QuotaBudget {
			t.Fatalf("err = %+v, want budget (a leaked RPM token would give QuotaRPM on the 2nd try)", qe)
		}
	}
	if st := h.adm.Stats(); st.RejectedBudget != 3 || st.RejectedRate != 0 {
		t.Errorf("stats = %+v", st)
	}
}

func TestAdmitDisabledLimitsAdmitAll(t *testing.T) {
	h := newHarness(t, nil)
	for _, eff := range []*Effective{Merge(), limitsEff(0, 0)} {
		for range 50 {
			tk, err := h.adm.Admit(h.req(h.soloK, eff, 10_000, 10_000))
			if err != nil {
				t.Fatal(err)
			}
			tk.Settle(1, 1)
		}
	}
	n := 0
	h.adm.buckets.Range(func(_, _ any) bool { n++; return true })
	if n != 0 {
		t.Errorf("%d key bucket sets allocated for unlimited keys", n)
	}
}

func TestAdmitOutputReservationRules(t *testing.T) {
	big := Merge(ScopedBody{Scope: store.ScopeOrg, Body: Body{DefaultOutputReservation: ip(2048)}})
	tests := []struct {
		name         string
		eff          *Effective
		requested    int
		modelMax     int
		choices      int
		wantReserved int64 // input is 100 and the price is 1 nano per token
	}{
		{"max_tokens wins", big, 300, 0, 1, 400},
		{"no limit uses the policy default", big, 0, 0, 1, 2148},
		{"built-in default is 4096", Merge(), 0, 0, 1, 4196},
		{"default is capped by the model maximum", big, 0, 1000, 1, 1100},
		{"model maximum does not cap an explicit request", big, 5000, 1000, 1, 5100},
		{"n multiplies the output", big, 300, 0, 3, 1000},
		{"n multiplies the default too", Merge(), 0, 0, 2, 8292},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal, 1<<40, 0, time.Time{})
			h.rebuild(t)
			r := h.req(h.soloK, tc.eff, 100, tc.requested)
			r.ModelMaxOutput, r.Choices = tc.modelMax, tc.choices
			if _, err := h.adm.Admit(r); err != nil {
				t.Fatal(err)
			}
			if got := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal).Reserved; got != tc.wantReserved {
				t.Errorf("reserved = %d, want %d", got, tc.wantReserved)
			}
		})
	}
}

func TestAdmitReservationPricedAtMostExpensiveTarget(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal, 1<<40, 0, time.Time{})
	h.rebuild(t)
	r := h.req(h.soloK, Merge(), 100, 100)
	r.Rates = []pricing.Rates{onePerToken, pricing.NewRates(3_000_000, 3_000_000), pricing.NewRates(2_000_000, 2_000_000)}
	if _, err := h.adm.Admit(r); err != nil {
		t.Fatal(err)
	}
	if got := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal).Reserved; got != 600 {
		t.Errorf("reserved = %d, want 600 (the 3x target)", got)
	}
}

// scopedHarness has key, team and org budgets for the team key.
func scopedHarness(t *testing.T, key, team, org int64) *harness {
	t.Helper()
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.teamK.ID, store.PeriodMonthly, key, 0, time.Time{})
	h.f.setBudget(t, store.ScopeTeam, h.f.teamID, store.PeriodMonthly, team, 0, time.Time{})
	h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodMonthly, org, 0, time.Time{})
	h.rebuild(t)
	return h
}

func TestAdmitChargesEveryScope(t *testing.T) {
	h := scopedHarness(t, 10_000, 10_000, 10_000)
	tk, err := h.adm.Admit(h.req(h.teamK, Merge(), 100, 100))
	if err != nil {
		t.Fatal(err)
	}
	scopes := []struct {
		s  store.ScopeType
		id string
	}{{store.ScopeKey, h.teamK.ID}, {store.ScopeTeam, h.f.teamID}, {store.ScopeOrg, h.f.orgID}}
	for _, sc := range scopes {
		if got := h.state(t, sc.s, sc.id, store.PeriodMonthly); got.Reserved != 200 || got.Spent != 0 {
			t.Errorf("%s reserved/spent = %d/%d, want 200/0", sc.s, got.Reserved, got.Spent)
		}
	}
	tk.Settle(150, 150)
	for _, sc := range scopes {
		if got := h.state(t, sc.s, sc.id, store.PeriodMonthly); got.Reserved != 0 || got.Spent != 150 {
			t.Errorf("%s reserved/spent = %d/%d, want 0/150 after settle", sc.s, got.Reserved, got.Spent)
		}
	}
}

func TestAdmitFirstExhaustedScopeOrder(t *testing.T) {
	tests := []struct {
		name           string
		key, team, org int64
		want           store.ScopeType
	}{
		{"key and org exhausted names key", 0, 10_000, 0, store.ScopeKey},
		{"only org exhausted names org", 10_000, 10_000, 0, store.ScopeOrg},
		{"team and org exhausted names team", 10_000, 0, 0, store.ScopeTeam},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := scopedHarness(t, tc.key, tc.team, tc.org)
			_, err := h.adm.Admit(h.req(h.teamK, Merge(), 1, 1))
			qe := asQuota(t, err)
			if qe.Kind != QuotaBudget || qe.Scope != tc.want || qe.Period != store.PeriodMonthly {
				t.Errorf("err = %+v, want budget exhausted at %s", qe, tc.want)
			}
		})
	}
}

func TestAdmitFirstExhaustedPeriodOrder(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal, 0, 0, time.Time{})
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 0, 0, time.Time{})
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodDaily, 0, 0, time.Time{})
	h.rebuild(t)
	_, err := h.adm.Admit(h.req(h.soloK, Merge(), 1, 1))
	if qe := asQuota(t, err); qe.Period != store.PeriodDaily {
		t.Errorf("period = %s, want daily first", qe.Period)
	}
}

func TestAdmitSoftRejectsOnlyWhenBalanceExhausted(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 100, 0, time.Time{})
	h.rebuild(t)
	// The reservation (2000) is far above the balance (100); soft still admits.
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 1000, 1000))
	if err != nil {
		t.Fatalf("soft must admit while the balance is above zero: %v", err)
	}
	if tk.ClampedOutput() != 0 {
		t.Error("soft mode must never clamp")
	}
	// The reservation now holds the balance below zero for everyone else.
	if _, err := h.adm.Admit(h.req(h.soloK, Merge(), 1, 1)); asQuota(t, err).Kind != QuotaBudget {
		t.Fatal("a concurrent request must see the first one's reservation")
	}
}

func TestAdmitSoftSettlesIntoNegativeThenRejects(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 100, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	tk.Settle(500, 500) // far above the limit: allowed to settle negative
	if s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly); s.Spent != 500 {
		t.Fatalf("spent = %d, want 500", s.Spent)
	}
	_, err = h.adm.Admit(h.req(h.soloK, Merge(), 1, 1))
	if qe := asQuota(t, err); qe.Kind != QuotaBudget || qe.Scope != store.ScopeKey {
		t.Fatalf("err = %+v, want budget exhausted at key", qe)
	}
}

func usage(in, out int) canonical.Usage {
	return canonical.Usage{PromptTokens: in, CompletionTokens: out}
}

func TestAdmitStrictClampsMaxTokens(t *testing.T) {
	// Price is 1 nano per token. Input 100; the request asks for 5000 output.
	// With 1000 left, the largest output whose reservation still leaves the
	// balance above zero is 1000 - 100 - 1 = 899.
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, strictEff(), 100, 5000))
	if err != nil {
		t.Fatal(err)
	}
	if got := tk.ClampedOutput(); got != 899 {
		t.Fatalf("ClampedOutput = %d, want 899", got)
	}
	// Both sides of the boundary, against Rates.Cost.
	if c := onePerToken.Cost(usage(100, 899)); c >= 1000 {
		t.Errorf("clamped reservation costs %d, must be below the 1000 balance", c)
	}
	if c := onePerToken.Cost(usage(100, 900)); c < 1000 {
		t.Errorf("a clamp of 900 would also fit (cost %d): 899 is not the largest", c)
	}
	if got := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly).Reserved; got != 999 {
		t.Errorf("reserved = %d, want the clamped cost 999", got)
	}
}

func TestAdmitStrictClampIsPerChoice(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 0, time.Time{})
	h.rebuild(t)
	r := h.req(h.soloK, strictEff(), 100, 5000)
	r.Choices = 2
	tk, err := h.adm.Admit(r)
	if err != nil {
		t.Fatal(err)
	}
	// 100 + 2*o < 1000  =>  o <= 449.
	if got := tk.ClampedOutput(); got != 449 {
		t.Errorf("ClampedOutput = %d, want 449 per choice", got)
	}
}

func TestAdmitStrictRejectsBelowFloor(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 300, 0, time.Time{})
	h.rebuild(t)
	// 300 - 100 input - 1 = 199 affordable output, below the 256 floor.
	_, err := h.adm.Admit(h.req(h.soloK, strictEff(), 100, 5000))
	qe := asQuota(t, err)
	if qe.Kind != QuotaBudget || qe.Scope != store.ScopeKey || qe.MaxOutput != 199 {
		t.Fatalf("err = %+v, want budget at key with MaxOutput 199", qe)
	}
	if got := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly).Reserved; got != 0 {
		t.Errorf("a rejected request left %d reserved", got)
	}
}

func TestAdmitStrictBoundaryAtFloor(t *testing.T) {
	// Exactly 256 affordable output is admitted; 255 is not.
	for _, tc := range []struct {
		limit  int64
		admit  bool
		maxOut int
	}{{100 + 256 + 1, true, 256}, {100 + 255 + 1, false, 255}} {
		h := newHarness(t, nil)
		h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, tc.limit, 0, time.Time{})
		h.rebuild(t)
		tk, err := h.adm.Admit(h.req(h.soloK, strictEff(), 100, 5000))
		if tc.admit != (err == nil) {
			t.Fatalf("limit %d: err = %v, want admit=%v", tc.limit, err, tc.admit)
		}
		if tc.admit && tk.ClampedOutput() != tc.maxOut {
			t.Errorf("limit %d: clamp = %d, want %d", tc.limit, tk.ClampedOutput(), tc.maxOut)
		}
		if !tc.admit && asQuota(t, err).MaxOutput != tc.maxOut {
			t.Errorf("limit %d: MaxOutput = %d, want %d", tc.limit, asQuota(t, err).MaxOutput, tc.maxOut)
		}
	}
}

func TestAdmitStrictFitsNoClamp(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 100_000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, strictEff(), 100, 500))
	if err != nil || tk.ClampedOutput() != 0 {
		t.Fatalf("clamp = %d, err = %v; want no clamp", tk.ClampedOutput(), err)
	}
}

func TestAdmitStrictClampGivesBackTPM(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 0, time.Time{})
	h.rebuild(t)
	strict := Merge(
		ScopedBody{Scope: store.ScopeOrg, Body: Body{BudgetEnforcement: "strict"}},
		ScopedBody{Scope: store.ScopeKey, Body: Body{RateLimits: &RateLimits{TPM: i64(10_000)}}},
	)
	if _, err := h.adm.Admit(h.req(h.soloK, strict, 100, 5000)); err != nil { // clamps to 899
		t.Fatal(err)
	}
	// Only 999 of the 10000 tokens are gone, not the unclamped 5100. A soft
	// request (the budget still has 1 nano left) of 9000 tokens must fit.
	if _, err := h.adm.Admit(h.req(h.soloK, limitsEff(0, 10_000), 4500, 4500)); err != nil {
		t.Fatalf("the clamped request kept too many TPM tokens: %v", err)
	}
}

func TestAdmitUnpricedRefusedUnderBudget(t *testing.T) {
	zero := pricing.NewRates(0, 0) // a price of 0 set on purpose
	for _, scope := range []store.ScopeType{store.ScopeKey, store.ScopeTeam, store.ScopeOrg} {
		t.Run(string(scope), func(t *testing.T) {
			h := newHarness(t, nil)
			id := map[store.ScopeType]string{store.ScopeKey: h.teamK.ID, store.ScopeTeam: h.f.teamID, store.ScopeOrg: h.f.orgID}[scope]
			h.f.setBudget(t, scope, id, store.PeriodMonthly, 1000, 0, time.Time{})
			h.rebuild(t)
			eff := limitsEff(1, 1000)
			r := h.req(h.teamK, eff, 300, 400)
			for name, rates := range map[string][]pricing.Rates{
				"unpriced":          {{}},
				"unpriced fallback": {onePerToken, {}},
				"no rates":          nil,
			} {
				r.Rates = rates
				if _, err := h.adm.Admit(r); !errors.Is(err, ErrUnpriced) {
					t.Fatalf("%s: err = %v, want ErrUnpriced", name, err)
				}
			}
			// The refusals gave back the only RPM token and the TPM tokens.
			r.Rates = []pricing.Rates{zero}
			if _, err := h.adm.Admit(r); err != nil {
				t.Fatalf("price 0: %v", err)
			}
		})
	}
	t.Run("no budget", func(t *testing.T) {
		h := newHarness(t, nil)
		r := h.req(h.soloK, Merge(), 300, 400)
		r.Rates = []pricing.Rates{{}}
		if _, err := h.adm.Admit(r); err != nil {
			t.Fatal(err)
		}
	})
}

func TestAdmitRejectsOutOfRange(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 0, time.Time{})
	h.rebuild(t)
	for name, v := range map[string]struct{ out, n int }{
		"n over the cap":   {1, MaxChoices + 1},
		"negative n":       {1, -1},
		"output over":      {MaxOutputTokens + 1, 1},
		"negative output":  {-1, 1},
		"overflow attempt": {1 << 62, 4},
	} {
		r := h.req(h.soloK, limitsEff(1, 1000), 1, v.out)
		r.Choices = v.n
		if _, err := h.adm.Admit(r); !errors.Is(err, ErrLimitOutOfRange) {
			t.Errorf("%s: err = %v, want ErrLimitOutOfRange", name, err)
		}
	}
	r := h.req(h.soloK, limitsEff(1, 0), 1, 1) // nothing was taken above
	if _, err := h.adm.Admit(r); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitSaturatesHugeEstimates(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 1000, 500, time.Time{})
	h.rebuild(t)
	huge := pricing.NewRates(math.MaxInt64, math.MaxInt64)
	r := h.req(h.soloK, Merge(), math.MaxInt, MaxOutputTokens)
	r.Choices, r.Rates = MaxChoices, []pricing.Rates{huge}
	if _, err := h.adm.Admit(r); err != nil {
		t.Fatal(err)
	}
	// The saturated reservation must not wrap the balance back to positive.
	if _, err := h.adm.Admit(h.req(h.soloK, Merge(), 1, 1)); asQuota(t, err).Kind != QuotaBudget {
		t.Fatalf("err = %v, want budget", err)
	}
}

func TestTicketAbandonKeepsRateCharge(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 10_000, 0, time.Time{})
	h.rebuild(t)
	for name, eff := range map[string]*Effective{"rpm": limitsEff(1, 0), "tpm": limitsEff(0, 200)} {
		tk, err := h.adm.Admit(h.req(h.soloK, eff, 100, 100))
		if err != nil {
			t.Fatal(err)
		}
		tk.Abandon()
		tk.Release() // no-op
		if s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly); s.Reserved != 0 || s.Spent != 0 {
			t.Errorf("%s: budget = %+v, want released", name, s)
		}
		if _, err := h.adm.Admit(h.req(h.soloK, eff, 100, 100)); !errors.Is(err, ErrRateLimited) {
			t.Errorf("%s: err = %v, want the charge kept", name, err)
		}
	}
	var none *Ticket
	none.Abandon()
}

func TestTicketSettleIdempotent(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 10_000, 0, time.Time{})
	h.rebuild(t)
	tk, _ := h.adm.Admit(h.req(h.soloK, Merge(), 100, 100))
	tk.Settle(150, 150)
	tk.Settle(150, 150)
	tk.Release()
	if s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly); s.Spent != 150 || s.Reserved != 0 {
		t.Errorf("state = %+v, want spent 150 reserved 0", s)
	}
}

func TestTicketReleaseRefundsEverything(t *testing.T) {
	h := scopedHarness(t, 10_000, 10_000, 10_000)
	eff := limitsEff(1, 1000)
	tk, err := h.adm.Admit(h.req(h.teamK, eff, 100, 100))
	if err != nil {
		t.Fatal(err)
	}
	tk.Release()
	for _, sc := range []struct {
		s  store.ScopeType
		id string
	}{{store.ScopeKey, h.teamK.ID}, {store.ScopeTeam, h.f.teamID}, {store.ScopeOrg, h.f.orgID}} {
		if got := h.state(t, sc.s, sc.id, store.PeriodMonthly); got.Reserved != 0 || got.Spent != 0 {
			t.Errorf("%s = %+v, want untouched", sc.s, got)
		}
	}
	// RPM 1 and TPM 1000 are back: a request using all of both is admitted.
	if _, err := h.adm.Admit(h.req(h.teamK, eff, 500, 500)); err != nil {
		t.Fatalf("release did not return the rate tokens: %v", err)
	}
}

func TestTicketReleaseAfterSettleIsNoop(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 10_000, 0, time.Time{})
	h.rebuild(t)
	eff := limitsEff(1, 0)
	tk, _ := h.adm.Admit(h.req(h.soloK, eff, 100, 100))
	tk.Settle(200, 200)
	tk.Release()
	if s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly); s.Spent != 200 {
		t.Errorf("spent = %d, want 200 kept", s.Spent)
	}
	if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); asQuota(t, err).Kind != QuotaRPM {
		t.Error("Release after Settle refunded the RPM token")
	}
}

func TestNilTicketIsSafe(t *testing.T) {
	var tk *Ticket
	tk.Settle(1, 1)
	tk.Release()
	if tk.ClampedOutput() != 0 {
		t.Error("nil ticket clamp")
	}
}
