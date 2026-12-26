package admin_test

import (
	"slices"
	"testing"
)

type sharedBudget struct {
	ID         string  `json:"id"`
	ProviderID *string `json:"provider_id"`
	KeyCount   int     `json:"key_count"`
	Budgets    []struct {
		Period string  `json:"period"`
		Limit  float64 `json:"limit_usd"`
	} `json:"budgets"`
}

type sharedKeyView struct {
	BudgetIDs []string `json:"budget_ids"`
	HasLimits bool     `json:"has_limits"`
}

func monthly(limit float64) []map[string]any {
	return []map[string]any{{"period": "monthly", "limit_usd": limit}}
}

// sharedKeyBody is a key with no budget of its own, drawing on ids.
func sharedKeyBody(name string, ids ...string) map[string]any {
	b := keyBody(name, map[string]any{"budget_ids": ids})
	delete(b, "unlimited_budget")
	delete(b, "budgets")
	return b
}

func TestSharedBudgets(t *testing.T) {
	f := newFx(t)
	base := apiBase + "/shared-budgets"
	prov := f.must(f.do("POST", apiBase+"/providers", map[string]any{"slug": "p", "type": "openai-compatible", "name": "p", "base_url": "https://p.example.com/v1"}), 201)
	all := f.must(f.do("POST", base, map[string]any{"name": "all", "budgets": monthly(10)}), 201)
	only := f.must(f.do("POST", base, map[string]any{"name": "only-p", "provider_id": prov, "budgets": monthly(5)}), 201)

	for name, body := range map[string]map[string]any{
		"no periods":     {"name": "x"},
		"empty periods":  {"name": "x", "budgets": []any{}},
		"no name":        {"budgets": monthly(1)},
		"bad provider":   {"name": "x", "provider_id": "prov_nope", "budgets": monthly(1)},
		"repeated":       {"name": "x", "budgets": append(monthly(1), monthly(2)...)},
		"negative limit": {"name": "x", "budgets": monthly(-1)},
	} {
		if r := f.do("POST", base, body); r.Code != 400 {
			t.Errorf("%s = %d %s, want 400", name, r.Code, r.Body)
		}
	}
	f.must(f.do("POST", base, map[string]any{"name": "all", "budgets": monthly(1)}), 409)
	// The id is its own field; it is not read from metadata.
	f.must(f.do("POST", apiBase+"/keys", sharedKeyBody("bad", "sbud_nope")), 400)

	// A budget that counts every provider states the key's budget; one limited
	// to a provider does not.
	f.must(f.do("POST", apiBase+"/keys", sharedKeyBody("provider only", only)), 400)
	f.must(f.do("POST", apiBase+"/keys", sharedKeyBody("none")), 400)
	key := f.must(f.do("POST", apiBase+"/keys", sharedKeyBody("shared", all, only, all)), 201)
	view := func() sharedKeyView {
		var k sharedKeyView
		f.do("GET", apiBase+"/keys/"+key, nil).JSON(t, &k)
		return k
	}
	if k := view(); !k.HasLimits || !slices.Equal(k.BudgetIDs, sorted(all, only)) {
		t.Errorf("key = %+v", k)
	}

	var got sharedBudget
	f.do("GET", base+"/"+only, nil).JSON(t, &got)
	if got.ProviderID == nil || *got.ProviderID != prov || got.KeyCount != 1 || len(got.Budgets) != 1 || got.Budgets[0].Limit != 5 {
		t.Errorf("budget = %+v", got)
	}

	// Deleting a budget in use is refused, and so is deleting its provider.
	f.must(f.do("DELETE", base+"/"+all, nil), 409)
	f.must(f.do("DELETE", apiBase+"/providers/"+prov, nil), 409)

	f.must(f.do("PATCH", base+"/"+all, map[string]any{"name": "everything"}), 200)
	f.must(f.do("PUT", base+"/"+all+"/daily", map[string]any{"limit_usd": 1}), 200)
	f.must(f.do("DELETE", base+"/"+all+"/daily", nil), 204)
	f.must(f.do("DELETE", base+"/"+all+"/monthly", nil), 400)

	// The limits route keeps the attachments unless budget_ids is sent, and
	// cannot take away the last thing that limits the key.
	limits := map[string]any{"allowed_models": []string{"*"}, "rate_limits": map[string]any{"rpm": 0, "tpm": 0}}
	f.must(f.do("PUT", apiBase+"/keys/"+key+"/limits", limits), 200)
	if k := view(); len(k.BudgetIDs) != 2 {
		t.Errorf("omitted budget_ids changed them: %+v", k)
	}
	limits["budget_ids"] = []string{}
	f.must(f.do("PUT", apiBase+"/keys/"+key+"/limits", limits), 400)
	if k := view(); len(k.BudgetIDs) != 2 {
		t.Errorf("a refused update changed them: %+v", k)
	}
	limits["unlimited_budget"] = true
	f.must(f.do("PUT", apiBase+"/keys/"+key+"/limits", limits), 200)
	if k := view(); len(k.BudgetIDs) != 0 {
		t.Errorf("[] kept them: %+v", k)
	}
	f.must(f.do("DELETE", base+"/"+all, nil), 204)
	f.must(f.do("DELETE", base+"/"+only, nil), 204)
	f.must(f.do("DELETE", apiBase+"/providers/"+prov, nil), 204)
}

// Deleting a key releases its shared budgets.
func TestDeletedKeyReleasesSharedBudget(t *testing.T) {
	f := newFx(t)
	base := apiBase + "/shared-budgets"
	id := f.must(f.do("POST", base, map[string]any{"name": "team", "budgets": monthly(1)}), 201)
	key := f.must(f.do("POST", apiBase+"/keys", sharedKeyBody("k", id)), 201)
	f.must(f.do("DELETE", base+"/"+id, nil), 409)
	f.must(f.do("DELETE", apiBase+"/keys/"+key, nil), 204)
	f.must(f.do("DELETE", base+"/"+id, nil), 204)

	f.must(f.do("GET", base+"/"+id, nil), 404)
}
