package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

type keyView struct {
	ID        string `json:"id"`
	HasLimits bool   `json:"has_limits"`
}

func (f *fx) keyView(r resp, want int) keyView {
	f.t.Helper()
	f.must(r, want)
	var k keyView
	r.JSON(f.t, &k)
	return k
}

// bareKey stores a key with no policy or budget, as before limits existed.
func (f *fx) bareKey() (id, plaintext string) {
	f.t.Helper()
	gk, err := secrets.GenerateKey()
	if err != nil {
		f.t.Fatal(err)
	}
	k, err := f.st.CreateVirtualKey(f.t.Context(), store.VirtualKey{OrgID: f.orgID, UserID: &f.adminID, Name: "old", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	if err != nil {
		f.t.Fatal(err)
	}
	return k.ID, gk.Plaintext.Reveal()
}

func budgeted(periods ...string) []map[string]any {
	out := []map[string]any{}
	for _, p := range periods {
		out = append(out, map[string]any{"period": p, "limit_usd": 5})
	}
	return out
}

func TestKeyCreateRequiresLimits(t *testing.T) {
	f := newFx(t)
	without := func(field string, extra map[string]any) map[string]any {
		b := keyBody("k", extra)
		delete(b, field)
		return b
	}
	for name, body := range map[string]map[string]any{
		"no models":           without("allowed_models", nil),
		"empty models":        keyBody("k", map[string]any{"allowed_models": []string{}}),
		"bad model":           keyBody("k", map[string]any{"allowed_models": []string{""}}),
		"no rate limits":      without("rate_limits", nil),
		"no rpm":              keyBody("k", map[string]any{"rate_limits": map[string]any{"tpm": 0}}),
		"no tpm":              keyBody("k", map[string]any{"rate_limits": map[string]any{"rpm": 0}}),
		"negative rpm":        keyBody("k", map[string]any{"rate_limits": map[string]any{"rpm": -1, "tpm": 0}}),
		"no expiry":           without("expires_at", nil),
		"no budget":           without("unlimited_budget", nil),
		"budget false":        keyBody("k", map[string]any{"unlimited_budget": false}),
		"both":                keyBody("k", map[string]any{"budgets": budgeted("daily")}),
		"empty budgets":       keyBody("k", map[string]any{"budgets": budgeted()}),
		"empty and unlimited": keyBody("k", map[string]any{"budgets": budgeted(), "unlimited_budget": false}),
		"bad period":          without("unlimited_budget", map[string]any{"budgets": budgeted("yearly")}),
		"period twice":        without("unlimited_budget", map[string]any{"budgets": budgeted("daily", "daily")}),
		"no amount":           without("unlimited_budget", map[string]any{"budgets": []any{map[string]any{"period": "daily"}}}),
	} {
		if r := f.do("POST", apiBase+"/keys", body); r.Code != 400 {
			t.Errorf("%s = %d %s, want 400", name, r.Code, r.Body)
		}
	}
	if ks, err := f.st.ListVirtualKeys(t.Context(), f.orgID); err != nil || len(ks) != 0 {
		t.Fatalf("refused requests left %d keys, %v", len(ks), err)
	}
	if k := f.keyView(f.do("POST", apiBase+"/keys", keyBody("all unlimited")), 201); !k.HasLimits {
		t.Error("unlimited key has_limits = false")
	}
	limited := without("unlimited_budget", map[string]any{"budgets": budgeted("daily", "total")})
	k := f.keyView(f.do("POST", apiBase+"/keys", limited), 201)
	if r := f.do("GET", apiBase+"/keys/"+k.ID+"/budgets", nil); strings.Count(string(r.Body), `"limit_usd":5`) != 2 {
		t.Errorf("budgets = %s", r.Body)
	}
}

// failBudgets is a store whose budget writes fail inside a transaction.
type failBudgets struct{ store.Store }

func (s failBudgets) InTx(ctx context.Context, fn func(store.Store) error) error {
	return s.Store.InTx(ctx, func(tx store.Store) error { return fn(failBudgets{tx}) })
}

func (failBudgets) UpsertBudget(context.Context, store.Budget) (store.Budget, error) {
	return store.Budget{}, errors.New("forced")
}

func TestKeyCreateIsOneTransaction(t *testing.T) {
	f := newFx(t, func(d *admin.Deps, _ *fx) { d.Store = failBudgets{d.Store} })
	body := keyBody("k", map[string]any{"budgets": budgeted("daily")})
	delete(body, "unlimited_budget")
	f.must(f.do("POST", apiBase+"/keys", body), 500)
	ks, err := f.st.ListVirtualKeys(t.Context(), f.orgID)
	if err != nil || len(ks) != 0 {
		t.Errorf("keys = %d, %v; want none", len(ks), err)
	}
	ps, err := f.st.ListPolicies(t.Context())
	if err != nil || len(ps) != 0 {
		t.Errorf("policies = %d, %v; want none", len(ps), err)
	}
}

func TestPutKeyLimits(t *testing.T) {
	f := newFx(t)
	id, _ := f.bareKey()
	base := apiBase + "/keys/" + id
	if k := f.keyView(f.do("GET", base, nil), 200); k.HasLimits {
		t.Error("bare key has_limits = true")
	}
	if r := f.do("GET", apiBase+"/keys", nil); !strings.Contains(string(r.Body), `"has_limits":false`) {
		t.Errorf("list = %s", r.Body)
	}
	if _, err := f.st.UpsertPolicy(t.Context(), store.ScopeKey, id, json.RawMessage(`{"deny":["x/*"]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.UpsertBudget(t.Context(), store.Budget{ScopeType: store.ScopeKey, ScopeID: id, Period: store.PeriodDaily, LimitNanoUSD: 1, SpentNanoUSD: 2_000_000_000, ResetAt: f.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	limits := map[string]any{"allowed_models": []string{"a/*"}, "rate_limits": map[string]any{"rpm": 3, "tpm": 4}, "budgets": budgeted("daily", "monthly")}
	if k := f.keyView(f.do("PUT", base+"/limits", limits), 200); !k.HasLimits {
		t.Error("has_limits = false after saving limits")
	}
	if r := f.do("GET", apiBase+"/keys", nil); !strings.Contains(string(r.Body), `"has_limits":true`) {
		t.Errorf("list = %s", r.Body)
	}
	if r := f.do("GET", base+"/policy", nil); !strings.Contains(string(r.Body), `"deny":["x/*"]`) || !strings.Contains(string(r.Body), `"rpm":3`) {
		t.Errorf("policy = %s", r.Body)
	}
	if r := f.do("GET", base+"/budgets", nil); !strings.Contains(string(r.Body), `"spent_usd":2`) || !strings.Contains(string(r.Body), "monthly") {
		t.Errorf("budgets = %s", r.Body)
	}

	// Replacing with no budget removes the rows.
	delete(limits, "budgets")
	limits["unlimited_budget"] = true
	f.must(f.do("PUT", base+"/limits", limits), 200)
	if r := f.do("GET", base+"/budgets", nil); strings.Contains(string(r.Body), "period") {
		t.Errorf("budgets = %s", r.Body)
	}
	for name, extra := range map[string]map[string]any{
		"expiry":    {"expires_at": nil},
		"no models": {"allowed_models": []string{}},
		"both":      {"budgets": budgeted("daily")},
	} {
		body := maps.Clone(limits)
		maps.Copy(body, extra)
		if r := f.do("PUT", base+"/limits", body); r.Code != 400 {
			t.Errorf("%s = %d %s, want 400", name, r.Code, r.Body)
		}
	}
	o := f.seedOtherOrg()
	f.must(f.do("PUT", apiBase+"/keys/"+o.keyID+"/limits", limits), 404)
}

func TestKeyLimitGuards(t *testing.T) {
	f := newFx(t)
	id, _ := f.bareKey()
	base := apiBase + "/keys/" + id
	full := map[string]any{"allow": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0}}
	// No budget and no statement that there is none.
	f.must(f.do("PUT", base+"/policy", full), 400)
	f.must(f.do("PUT", base+"/budgets/daily", map[string]any{"limit_usd": 1}), 200)
	f.must(f.do("PUT", base+"/policy", full), 200)
	for name, body := range map[string]string{
		"empty":    `{}`,
		"no allow": `{"rate_limits":{"rpm":0,"tpm":0}}`,
		"no rpm":   `{"allow":["*"],"rate_limits":{"tpm":0}}`,
		"no tpm":   `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":null}}`,
	} {
		if r := f.do("PUT", base+"/policy", json.RawMessage(body)); r.Code != 400 {
			t.Errorf("%s = %d %s, want 400", name, r.Code, r.Body)
		}
	}
	// The last budget cannot go, and the refusal leaves it in place.
	f.must(f.do("DELETE", base+"/budgets/daily", nil), 400)
	if r := f.do("GET", base+"/budgets", nil); !strings.Contains(string(r.Body), "daily") {
		t.Fatalf("budgets = %s", r.Body)
	}
	open := maps.Clone(full)
	open["unlimited_budget"] = true
	f.must(f.do("PUT", base+"/policy", open), 200)
	f.must(f.do("DELETE", base+"/budgets/daily", nil), 204)
	// Without a budget, unlimited_budget cannot be taken back.
	f.must(f.do("PUT", base+"/policy", full), 400)

	team := f.must(f.do("POST", apiBase+"/teams", map[string]any{"slug": "t"}), 201)
	for _, path := range []string{"/org/policy", "/teams/" + team + "/policy"} {
		for _, v := range []bool{true, false} {
			if r := f.do("PUT", apiBase+path, map[string]any{"unlimited_budget": v}); r.Code != 400 {
				t.Errorf("%s unlimited_budget %v = %d, want 400", path, v, r.Code)
			}
		}
	}
}

// A key from before limits existed is refused, then works with the same key
// string once an admin saves its limits.
func TestKeyUpgradePath(t *testing.T) {
	p := newPgFx(t, pgOK)
	id, _ := p.bareKey()
	p.publish()
	run := func() resp { return p.do("POST", apiBase+"/playground/run", runBody(id, "", "pg/a", "hi")) }
	if r := run(); r.Code != 403 || !strings.Contains(string(r.Body), "key_limits_missing") {
		t.Fatalf("before = %d %s", r.Code, r.Body)
	}
	p.must(p.do("PUT", apiBase+"/keys/"+id+"/limits", map[string]any{
		"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0}, "unlimited_budget": true,
	}), 200)
	p.publish()
	if r := run(); r.Code != 200 {
		t.Fatalf("after = %d %s", r.Code, r.Body)
	}
}

func TestHardeningPolicyFields(t *testing.T) {
	f := newFx(t)
	id, _ := f.bareKey()
	base := apiBase + "/keys/" + id
	f.must(f.do("PUT", base+"/limits", map[string]any{
		"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0}, "unlimited_budget": true,
	}), 200)
	f.must(f.do("PUT", base+"/policy", map[string]any{
		"allow": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0, "max_parallel": 7},
		"unlimited_budget": true, "extra_fields": []string{"x_vendor"},
	}), 200)
	// The limits route carries neither field and must keep both.
	f.must(f.do("PUT", base+"/limits", map[string]any{
		"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 5, "tpm": 0}, "unlimited_budget": true,
	}), 200)
	got := string(f.do("GET", base+"/policy", nil).Body)
	for _, want := range []string{`"max_parallel":7`, `"extra_fields":["x_vendor"]`} {
		if !strings.Contains(got, want) {
			t.Errorf("policy = %s, want %s", got, want)
		}
	}
	f.must(f.do("PUT", apiBase+"/org/policy", map[string]any{"extra_fields": []string{"*"}}), 400)
}
