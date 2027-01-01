package admin_test

import (
	"strings"
	"testing"
)

func TestProviderLimitsAPI(t *testing.T) {
	f := newFx(t)
	provider := f.mkProvider("limited")
	cred := f.must(f.do("POST", apiBase+"/providers/"+provider+"/credentials", map[string]any{"label": "one", "secret": "sk-test-not-real"}), 201)
	base := apiBase + "/providers/" + provider

	for _, bad := range []map[string]any{
		{"rpm": -1}, {"tpm": 2_000_000_000}, {"budget_usd": -1}, {"budget_usd": 5}, {"budget_usd": 5, "budget_period": "hourly"},
	} {
		f.must(f.do("PUT", base+"/limits", bad), 400)
	}
	f.must(f.do("PUT", apiBase+"/providers/prov_nope/limits", map[string]any{"rpm": 1}), 404)
	f.must(f.do("PUT", base+"/credentials/cred_nope/limits", map[string]any{"rpm": 1}), 404)

	f.must(f.do("PUT", base+"/limits", map[string]any{"rpm": 10, "budget_usd": 2.5, "budget_period": "daily"}), 200)
	f.must(f.do("PUT", base+"/credentials/"+cred+"/limits", map[string]any{"tpm": 500}), 200)
	read := func() (out struct {
		Provider struct {
			RPM       int64   `json:"rpm"`
			BudgetUSD float64 `json:"budget_usd"`
			ResetsAt  *string `json:"resets_at"`
		}
		Credentials []struct {
			ID    string
			Limit struct{ TPM int64 }
		}
	}) {
		r := f.do("GET", base+"/limits", nil)
		f.must(r, 200)
		if strings.Contains(string(r.Body), "sk-test-not-real") {
			t.Fatalf("the secret is in the answer: %s", r.Body)
		}
		r.JSON(t, &out)
		return out
	}
	got := read()
	if got.Provider.RPM != 10 || got.Provider.BudgetUSD != 2.5 || len(got.Credentials) != 1 || got.Credentials[0].Limit.TPM != 500 {
		t.Errorf("limits = %+v", got)
	}
	f.must(f.do("PUT", base+"/limits", map[string]any{}), 200)
	if got = read(); got.Provider.RPM != 0 || got.Provider.BudgetUSD != 0 || got.Provider.ResetsAt != nil {
		t.Errorf("after removal = %+v", got)
	}
}
