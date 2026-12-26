package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

// Limit policies (WI-65): named limits an admin defines and gives to keys.
// Nothing on the request path reads them: assigning or editing one writes its
// limits onto each key's own policy, budget rows and shared budgets, so the
// data plane enforces them as it always has.

// policyLimits is the stored body of a limit policy and the limit part of the
// requests that write one.
type policyLimits struct {
	AllowedModels []string    `json:"allowed_models"`
	DeniedModels  []string    `json:"denied_models,omitempty"`
	RateLimits    *policyRate `json:"rate_limits"`
	// Budgets are the limit per period. A shared policy keeps them on its pot,
	// not in the body.
	Budgets         []budgetInput `json:"budgets,omitempty"`
	UnlimitedBudget bool          `json:"unlimited_budget,omitempty"`
	// ProviderBudgetIDs are provider-only shared budgets every key also draws from.
	ProviderBudgetIDs []string `json:"provider_budget_ids,omitempty"`
	RequestLogging    *bool    `json:"request_logging,omitempty"`
	ZeroRetention     *bool    `json:"zero_retention,omitempty"`
}

type policyRate struct {
	RPM *int64 `json:"rpm"`
	TPM *int64 `json:"tpm"`
}

type limitPolicyRequest struct {
	Name       string `json:"name"`
	BudgetMode string `json:"budget_mode"`
	policyLimits
}

type limitPolicyDTO struct {
	ID                string      `json:"id"`
	Name              string      `json:"name"`
	BudgetMode        string      `json:"budget_mode"`
	AllowedModels     []string    `json:"allowed_models"`
	DeniedModels      []string    `json:"denied_models"`
	RateLimits        *policyRate `json:"rate_limits"`
	Budgets           []budgetDTO `json:"budgets"`
	UnlimitedBudget   bool        `json:"unlimited_budget"`
	ProviderBudgetIDs []string    `json:"provider_budget_ids"`
	RequestLogging    *bool       `json:"request_logging"`
	ZeroRetention     *bool       `json:"zero_retention"`
	// Complete says the policy states every limit, so a key can be given it.
	Complete bool `json:"complete"`
	// KeyCount is null for a caller who sees only their own keys.
	KeyCount  *int      `json:"key_count"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// namedPolicy is a stored limit policy with its body read and, when shared,
// its pot's budget rows.
type namedPolicy struct {
	store.LimitPolicy
	limits policyLimits
	pot    []store.Budget
}

func (p namedPolicy) complete() bool {
	l := p.limits
	if len(l.AllowedModels) == 0 || l.RateLimits == nil || l.RateLimits.RPM == nil || l.RateLimits.TPM == nil {
		return false
	}
	if p.BudgetMode == store.BudgetShared {
		return len(p.pot) > 0
	}
	return l.UnlimitedBudget || len(l.Budgets) > 0
}

func loadPolicy(ctx context.Context, st store.Store, p store.LimitPolicy) (namedPolicy, error) {
	out := namedPolicy{LimitPolicy: p}
	if err := json.Unmarshal(p.Body, &out.limits); err != nil {
		return out, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	if p.SharedBudgetID != nil {
		var err error
		if out.pot, err = scopeBudgets(ctx, st, store.ScopeShared, *p.SharedBudgetID); err != nil {
			return out, err
		}
	}
	return out, nil
}

// orgLimitPolicy loads a limit policy of the actor's org.
func orgLimitPolicy(ctx context.Context, st store.Store, id string) (namedPolicy, error) {
	p, err := st.GetLimitPolicy(ctx, id)
	if err != nil {
		return namedPolicy{}, mapStoreError(opRead, err)
	}
	if p.OrgID != principalFrom(ctx).User.OrgID {
		return namedPolicy{}, notFound()
	}
	return loadPolicy(ctx, st, p)
}

// assignablePolicy loads a policy that a key can be given.
func assignablePolicy(ctx context.Context, st store.Store, id string) (namedPolicy, error) {
	p, err := orgLimitPolicy(ctx, st, id)
	var ae apiError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return p, invalidReference("policy_id does not refer to an existing policy")
	}
	if err != nil {
		return p, err
	}
	if !p.complete() {
		return p, badRequest("this policy does not set models, rate limits and a budget yet: edit it first")
	}
	return p, nil
}

// apply writes the policy's limits onto a key. Spend recorded for a period the
// key keeps stays. Fields of the key policy that a limit policy does not own
// are left as they are. It must run inside a transaction.
func (p namedPolicy) apply(ctx context.Context, tx store.Store, keyID string) error {
	l := p.limits
	old, err := keyPolicyBody(ctx, tx, keyID)
	if err != nil {
		return err
	}
	fields := map[string]json.RawMessage{}
	if len(old) > 0 {
		if err := json.Unmarshal(old, &fields); err != nil {
			return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
	}
	for _, k := range []string{"allow", "deny", "unlimited_budget", "tracing", "zero_retention"} {
		delete(fields, k)
	}
	set := func(name string, v any) {
		b, _ := json.Marshal(v) // strings, numbers and booleans
		fields[name] = b
	}
	set("allow", l.AllowedModels)
	if len(l.DeniedModels) > 0 {
		set("deny", l.DeniedModels)
	}
	rate := map[string]int64{"rpm": *l.RateLimits.RPM, "tpm": *l.RateLimits.TPM}
	if prev, err := policy.Parse(old); err == nil && prev.RateLimits != nil && prev.RateLimits.MaxParallel != nil {
		rate["max_parallel"] = *prev.RateLimits.MaxParallel
	}
	set("rate_limits", rate)
	if l.RequestLogging != nil {
		set("tracing", *l.RequestLogging)
	}
	if l.ZeroRetention != nil {
		set("zero_retention", *l.ZeroRetention)
	}
	var budgets []store.Budget
	attach := slices.Clone(l.ProviderBudgetIDs)
	switch {
	case p.BudgetMode == store.BudgetShared:
		attach = append(attach, *p.SharedBudgetID)
	case l.UnlimitedBudget:
		set("unlimited_budget", true)
	default:
		if budgets, err = budgetRows(store.ScopeKey, l.Budgets); err != nil {
			return err
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return badRequest("request body is not valid JSON")
	}
	if _, err := tx.UpsertPolicy(ctx, store.ScopeKey, keyID, body); err != nil {
		return mapStoreError(opWrite, err)
	}
	for _, period := range budgetPeriods {
		if slices.ContainsFunc(budgets, func(b store.Budget) bool { return b.Period == period }) {
			continue
		}
		if err := tx.DeleteBudget(ctx, store.ScopeKey, keyID, period); err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opDelete, err)
		}
	}
	for _, b := range budgets {
		b.ScopeID = keyID
		if _, err := tx.UpsertBudget(ctx, b); err != nil {
			return mapStoreError(opWrite, err)
		}
	}
	if err := tx.SetKeySharedBudgets(ctx, keyID, attach); err != nil {
		return mapStoreError(opWrite, err)
	}
	return nil
}

// setKeyPolicy gives a key the policy and records it on the key.
func setKeyPolicy(ctx context.Context, tx store.Store, k store.VirtualKey, p namedPolicy) (store.VirtualKey, error) {
	if err := p.apply(ctx, tx, k.ID); err != nil {
		return k, err
	}
	k.PolicyID = &p.ID
	k, err := tx.UpdateVirtualKey(ctx, k)
	if err != nil {
		return k, mapStoreError(opWrite, err)
	}
	return k, nil
}

// ownedChanged reports whether a new key policy body differs from the old one
// in a field the key's limit policy owns.
func ownedChanged(old, next json.RawMessage) bool {
	pick := func(raw json.RawMessage) string {
		b, err := policy.Parse(raw)
		if err != nil {
			return ""
		}
		var rpm, tpm *int64
		if b.RateLimits != nil {
			rpm, tpm = b.RateLimits.RPM, b.RateLimits.TPM
		}
		out, _ := json.Marshal([]any{b.Allow, b.Deny, rpm, tpm, b.Tracing, b.ZeroRetention, unlimited(b)})
		return string(out)
	}
	return pick(old) != pick(next)
}

// errOnPolicy refuses a per-key limit write on a key that has a limit policy.
var errOnPolicy = apiError{Status: http.StatusConflict, Code: codeInUse,
	Message: "this key's limits come from its policy: edit the policy or give the key another one"}

// check validates a request and returns the body to store and its budget rows.
func (in limitPolicyRequest) check(ctx context.Context, tx store.Store) (policyLimits, []store.Budget, error) {
	l := in.policyLimits
	fail := func(msg string) (policyLimits, []store.Budget, error) { return l, nil, badRequest(msg) }
	if err := checkBudgetName(in.Name); err != nil {
		return l, nil, err
	}
	mode := store.BudgetMode(in.BudgetMode)
	if mode != store.BudgetPerKey && mode != store.BudgetShared {
		return fail("budget_mode must be per_key or shared")
	}
	if len(l.AllowedModels) == 0 {
		return fail(`allowed_models is required: list at least one model, or ["*"] for any`)
	}
	if l.RateLimits == nil || l.RateLimits.RPM == nil || l.RateLimits.TPM == nil {
		return fail("rate_limits.rpm and rate_limits.tpm are required: 0 means no limit")
	}
	raw, err := json.Marshal(map[string]any{"allow": l.AllowedModels, "deny": l.DeniedModels,
		"rate_limits": map[string]int64{"rpm": *l.RateLimits.RPM, "tpm": *l.RateLimits.TPM}})
	if err != nil {
		return fail("request body is not valid JSON")
	}
	if err := policy.Validate(raw); err != nil {
		return fail(err.Error()) // never echoes body content
	}
	rows, err := budgetRows(store.ScopeShared, l.Budgets)
	if err != nil {
		return l, nil, err
	}
	switch {
	case mode == store.BudgetShared && (l.UnlimitedBudget || len(rows) == 0):
		return fail("a shared policy needs at least one budget")
	case mode == store.BudgetPerKey && l.UnlimitedBudget == (len(rows) > 0):
		return fail("set exactly one of budgets (at least one) or unlimited_budget: true")
	}
	orgID := principalFrom(ctx).User.OrgID
	if len(l.ProviderBudgetIDs) > 0 {
		ids, err := checkBudgetIDs(ctx, tx, orgID, l.ProviderBudgetIDs)
		if err != nil {
			return l, nil, err
		}
		for _, id := range ids {
			b, err := tx.GetSharedBudget(ctx, id)
			if err != nil {
				return l, nil, mapStoreError(opRead, err)
			}
			if b.ProviderID == nil {
				return fail("provider_budget_ids takes budgets of one provider only")
			}
		}
		l.ProviderBudgetIDs = ids
	}
	return l, rows, nil
}

// savePolicy writes the policy row and its pot, then applies the limits to every key
// on it. It must run inside a transaction.
func savePolicy(ctx context.Context, tx store.Store, cur store.LimitPolicy, in limitPolicyRequest) (namedPolicy, error) {
	var out namedPolicy
	l, rows, err := in.check(ctx, tx)
	if err != nil {
		return out, err
	}
	orgID := principalFrom(ctx).User.OrgID
	mode := store.BudgetMode(in.BudgetMode)
	var keys []store.VirtualKey
	if cur.ID != "" {
		if keys, err = policyKeysOf(ctx, tx, orgID, cur.ID); err != nil {
			return out, err
		}
		if mode != cur.BudgetMode && len(keys) > 0 {
			return out, apiError{Status: http.StatusConflict, Code: codeInUse,
				Message: "budget_mode cannot change while keys use this policy"}
		}
	}
	oldPot := cur.SharedBudgetID
	pot := oldPot
	if mode == store.BudgetShared {
		if pot == nil {
			b, err := tx.CreateSharedBudget(ctx, store.SharedBudget{OrgID: orgID, Name: in.Name})
			if err != nil {
				return out, mapStoreError(opWrite, err)
			}
			pot = &b.ID
		} else if cur.Name != in.Name {
			if _, err := tx.RenameSharedBudget(ctx, *pot, in.Name); err != nil {
				return out, mapStoreError(opWrite, err)
			}
		}
		for _, period := range budgetPeriods {
			if slices.ContainsFunc(rows, func(b store.Budget) bool { return b.Period == period }) {
				continue
			}
			if err := tx.DeleteBudget(ctx, store.ScopeShared, *pot, period); err != nil && !errors.Is(err, store.ErrNotFound) {
				return out, mapStoreError(opDelete, err)
			}
		}
		for _, row := range rows {
			row.ScopeID = *pot
			if _, err := tx.UpsertBudget(ctx, row); err != nil {
				return out, mapStoreError(opWrite, err)
			}
		}
		l.Budgets = nil
	} else {
		pot = nil
	}
	body, err := json.Marshal(l)
	if err != nil {
		return out, badRequest("request body is not valid JSON")
	}
	next := cur
	next.OrgID, next.Name, next.BudgetMode, next.Body, next.SharedBudgetID = orgID, in.Name, mode, body, pot
	if cur.ID == "" {
		next, err = tx.CreateLimitPolicy(ctx, next)
	} else {
		next, err = tx.UpdateLimitPolicy(ctx, next)
	}
	if err != nil {
		return out, mapStoreError(opWrite, err)
	}
	if oldPot != nil && pot == nil {
		if err := dropPot(ctx, tx, *oldPot); err != nil {
			return out, err
		}
	}
	if out, err = loadPolicy(ctx, tx, next); err != nil {
		return out, err
	}
	for _, k := range keys {
		if err := out.apply(ctx, tx, k.ID); err != nil {
			return out, err
		}
	}
	return out, nil
}

// dropPot deletes a pot no key draws from. One that keys still use stays.
func dropPot(ctx context.Context, tx store.Store, id string) error {
	counts, err := keyCounts(ctx, tx)
	if err != nil || counts[id] > 0 {
		return err
	}
	if err := tx.DeleteSharedBudget(ctx, id); err != nil {
		return mapStoreError(opDelete, err)
	}
	return nil
}

// policyKeysOf returns the org's keys on a policy.
func policyKeysOf(ctx context.Context, st store.Store, orgID, policyID string) ([]store.VirtualKey, error) {
	keys, err := st.ListVirtualKeys(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	return slices.DeleteFunc(keys, func(k store.VirtualKey) bool { return k.PolicyID == nil || *k.PolicyID != policyID }), nil
}

// inPolicyBody reports whether a limit policy lists the provider budget.
func inPolicyBody(ctx context.Context, st store.Store, orgID, budgetID string) (bool, error) {
	items, err := st.ListLimitPolicies(ctx, orgID)
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	for _, p := range items {
		var l policyLimits
		if err := json.Unmarshal(p.Body, &l); err == nil && slices.Contains(l.ProviderBudgetIDs, budgetID) {
			return true, nil
		}
	}
	return false, nil
}

// response shows a policy. A caller who sees only their own keys gets neither
// the key count nor what other keys have spent.
func (p namedPolicy) response(ctx context.Context, st store.Store) (limitPolicyDTO, error) {
	l := p.limits
	out := limitPolicyDTO{ID: p.ID, Name: p.Name, BudgetMode: string(p.BudgetMode),
		AllowedModels: orEmpty(l.AllowedModels), DeniedModels: orEmpty(l.DeniedModels), RateLimits: l.RateLimits,
		Budgets: []budgetDTO{}, UnlimitedBudget: l.UnlimitedBudget, ProviderBudgetIDs: orEmpty(l.ProviderBudgetIDs),
		RequestLogging: l.RequestLogging, ZeroRetention: l.ZeroRetention, Complete: p.complete(),
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC()}
	u := principalFrom(ctx).User
	if p.BudgetMode == store.BudgetShared {
		for _, b := range p.pot {
			out.Budgets = append(out.Budgets, toBudgetDTO(b))
		}
	} else {
		for _, b := range l.Budgets {
			out.Budgets = append(out.Budgets, budgetDTO{Period: b.Period, LimitUSD: *b.LimitUSD})
		}
	}
	if scoped(u) {
		for i := range out.Budgets {
			out.Budgets[i].SpentUSD, out.Budgets[i].ResetAt = 0, nil
		}
		return out, nil
	}
	keys, err := policyKeysOf(ctx, st, u.OrgID, p.ID)
	if err != nil {
		return out, err
	}
	n := len(keys)
	out.KeyCount = &n
	return out, nil
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (a *api) listLimitPolicies(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	items, err := a.st.ListLimitPolicies(ctx, principalFrom(ctx).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(items, func(p store.LimitPolicy) string { return p.ID }, r.URL.Query(),
		func(p store.LimitPolicy) any {
			n, lerr := loadPolicy(ctx, a.st, p)
			if lerr != nil {
				err = errors.Join(err, lerr)
				return nil
			}
			d, rerr := n.response(ctx, a.st)
			err = errors.Join(err, rerr)
			return d
		})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getLimitPolicy(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := orgLimitPolicy(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	out, err := p.response(ctx, a.st)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *api) createLimitPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.writeLimitPolicy(w, r, http.StatusCreated, "")
}

// updateLimitPolicy replaces a policy. Every key on it gets the new limits in
// the same transaction.
func (a *api) updateLimitPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.writeLimitPolicy(w, r, http.StatusOK, r.PathValue("id"))
}

func (a *api) writeLimitPolicy(w http.ResponseWriter, r *http.Request, status int, id string) error {
	var req limitPolicyRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	var out limitPolicyDTO
	err := a.st.InTx(ctx, func(tx store.Store) error {
		var cur store.LimitPolicy
		if id != "" {
			p, err := orgLimitPolicy(ctx, tx, id)
			if err != nil {
				return err
			}
			cur = p.LimitPolicy
		}
		p, err := savePolicy(ctx, tx, cur, req)
		if err != nil {
			return err
		}
		out, err = p.response(ctx, tx)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, status, out)
	return nil
}

func (a *api) deleteLimitPolicy(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	err := a.st.InTx(ctx, func(tx store.Store) error {
		p, err := orgLimitPolicy(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := tx.DeleteLimitPolicy(ctx, p.ID); err != nil {
			return mapStoreError(opDelete, err)
		}
		if p.SharedBudgetID != nil {
			return dropPot(ctx, tx, *p.SharedBudgetID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
