package admin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

const (
	nanoPerUSD   = 1_000_000_000
	maxBudgetUSD = 1_000_000_000
)

// policyKeys are the body fields internal/policy interprets. The parser ignores
// others, so the API refuses them rather than store a typo that does nothing.
var policyKeys = []string{"allow", "deny", "required_metadata", "rate_limits", "budget_enforcement", "default_output_reservation", "tracing", "zero_retention", "unlimited_budget", "extra_fields", "guardrails", "skills"}

// getKeyPolicy returns the key-scope policy body, {} when there is none.
func (a *api) getKeyPolicy(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.getPolicy(w, r, store.ScopeKey, k.ID)
}

// putKeyPolicy replaces the key-scope policy. The new policy must keep the
// key's limits complete.
func (a *api) putKeyPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.putPolicy(w, r, store.ScopeKey, func() (string, error) {
		k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
		return k.ID, err
	})
}

// getOrgPolicy returns the organisation's policy body, {} when there is none.
func (a *api) getOrgPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.getPolicy(w, r, store.ScopeOrg, principalFrom(r.Context()).User.OrgID)
}

func (a *api) putOrgPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.putPolicy(w, r, store.ScopeOrg, func() (string, error) {
		return principalFrom(r.Context()).User.OrgID, nil
	})
}

// getTeamPolicy returns a team's policy body, {} when there is none.
func (a *api) getTeamPolicy(w http.ResponseWriter, r *http.Request) error {
	t, err := a.orgTeam(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.getPolicy(w, r, store.ScopeTeam, t.ID)
}

func (a *api) putTeamPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.putPolicy(w, r, store.ScopeTeam, func() (string, error) {
		t, err := a.orgTeam(r.Context(), a.st, r.PathValue("id"))
		return t.ID, err
	})
}

func (a *api) getPolicy(w http.ResponseWriter, r *http.Request, scope store.ScopeType, id string) error {
	p, err := a.st.GetPolicy(r.Context(), scope, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return mapStoreError(opRead, err)
	}
	writeJSON(w, http.StatusOK, orRaw(p.Body, "{}"))
	return nil
}

// putPolicy validates the body, then replaces the policy of the scope owner
// names. At org and team scope {} removes it.
func (a *api) putPolicy(w http.ResponseWriter, r *http.Request, scope store.ScopeType, owner func() (string, error)) error {
	var req map[string]json.RawMessage
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req == nil {
		return badRequest("request body must be a JSON object")
	}
	for k := range req {
		if !slices.Contains(policyKeys, k) {
			return badRequest("request body has an unknown or invalid field")
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return badRequest("request body is not valid JSON")
	}
	parsed, err := policy.Parse(body)
	if err != nil {
		return badRequest(err.Error()) // never echoes body content
	}
	if _, set := req["unlimited_budget"]; set && scope != store.ScopeKey {
		return badRequest("unlimited_budget can only be set on a key policy")
	}
	if _, set := req["extra_fields"]; set && scope != store.ScopeKey {
		return badRequest("extra_fields can only be set on a key policy")
	}
	if scope == store.ScopeKey && !statesLimits(parsed) {
		return badRequest("a key policy must set allow, rate_limits.rpm and rate_limits.tpm")
	}
	ctx := r.Context()
	id, err := owner()
	if err != nil {
		return err
	}
	switch {
	case scope == store.ScopeKey:
		err = a.st.InTx(ctx, func(tx store.Store) error {
			k, err := tx.GetVirtualKey(ctx, id)
			if err != nil {
				return mapStoreError(opRead, err)
			}
			if k.PolicyID != nil {
				old, err := keyPolicyBody(ctx, tx, id)
				if err != nil {
					return err
				}
				if ownedChanged(old, body) {
					return errOnPolicy
				}
			}
			budgeted, err := keyHasBudget(ctx, tx, id)
			if err != nil {
				return err
			}
			if !budgeted && !unlimited(parsed) {
				return badRequest("a key without a budget must set unlimited_budget to true")
			}
			if _, err := tx.UpsertPolicy(ctx, scope, id, body); err != nil {
				return mapStoreError(opWrite, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	case len(req) == 0:
		if err := a.st.DeletePolicy(ctx, scope, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opDelete, err)
		}
	default:
		if _, err := a.st.UpsertPolicy(ctx, scope, id, body); err != nil {
			return mapStoreError(opWrite, err)
		}
	}
	writeJSON(w, http.StatusOK, json.RawMessage(body))
	return nil
}

// statesLimits reports whether a key policy sets the model and rate limits.
func statesLimits(b policy.Body) bool {
	return b.Allow != nil && b.RateLimits != nil && b.RateLimits.RPM != nil && b.RateLimits.TPM != nil
}

func unlimited(b policy.Body) bool { return b.UnlimitedBudget != nil && *b.UnlimitedBudget }

// hasLimits reports whether a key with this key-scope policy body states every
// limit, by the same rule the data plane applies.
func hasLimits(body json.RawMessage, hasBudget bool) bool {
	b, err := policy.Parse(body)
	return err == nil && statesLimits(b) && (hasBudget || unlimited(b))
}

var budgetPeriods = []store.Period{store.PeriodDaily, store.PeriodWeekly, store.PeriodMonthly, store.PeriodTotal}

// keyBudgets returns the key-scope budget rows in period order.
func keyBudgets(ctx context.Context, st store.Store, keyID string) ([]store.Budget, error) {
	return scopeBudgets(ctx, st, store.ScopeKey, keyID)
}

// keyHasBudget reports whether the key has a budget of its own or a shared one
// that counts every provider.
func keyHasBudget(ctx context.Context, st store.Store, keyID string) (bool, error) {
	own, err := keyBudgets(ctx, st, keyID)
	if err != nil || len(own) > 0 {
		return len(own) > 0, err
	}
	shared, err := sharedByKey(ctx, st, principalFrom(ctx).User.OrgID)
	return shared[keyID].covers, err
}

// keyPolicyBody returns the key-scope policy body, nil when there is none.
func keyPolicyBody(ctx context.Context, st store.Store, keyID string) (json.RawMessage, error) {
	p, err := st.GetPolicy(ctx, store.ScopeKey, keyID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, mapStoreError(opRead, err)
	}
	return p.Body, nil
}

// keyResponse is k as the API shows it.
func keyResponse(ctx context.Context, st store.Store, k store.VirtualKey) (keyDTO, error) {
	body, err := keyPolicyBody(ctx, st, k.ID)
	if err != nil {
		return keyDTO{}, err
	}
	budgets, err := keyBudgets(ctx, st, k.ID)
	if err != nil {
		return keyDTO{}, err
	}
	shared, err := sharedByKey(ctx, st, k.OrgID)
	if err != nil {
		return keyDTO{}, err
	}
	s := shared[k.ID]
	out := toKeyDTO(k, hasLimits(body, len(budgets) > 0 || s.covers))
	out.BudgetIDs = append(out.BudgetIDs, s.ids...)
	return out, nil
}

// limitsInput is the set of limits a key is created or edited with. Every
// field is required: nothing omitted means unlimited.
type limitsInput struct {
	AllowedModels []string `json:"allowed_models"`
	RateLimits    *struct {
		RPM *int64 `json:"rpm"`
		TPM *int64 `json:"tpm"`
	} `json:"rate_limits"`
	Budgets         []budgetInput `json:"budgets"`
	UnlimitedBudget *bool         `json:"unlimited_budget"`
	// BudgetIDs names the shared budgets the key draws from. Absent keeps what
	// the key has; [] removes them.
	BudgetIDs []string `json:"budget_ids"`
}

type budgetInput struct {
	Period   string   `json:"period"`
	LimitUSD *float64 `json:"limit_usd"`
}

// keyLimits is a validated limitsInput.
type keyLimits struct {
	allow     []string
	rpm, tpm  int64
	budgets   []store.Budget // no ScopeID yet
	unlimited bool
	budgetIDs []string // nil: keep the attachments
}

func (in limitsInput) empty() bool {
	return in.AllowedModels == nil && in.RateLimits == nil && in.Budgets == nil && in.UnlimitedBudget == nil && in.BudgetIDs == nil
}

func (in limitsInput) check() (keyLimits, error) {
	var l keyLimits
	if len(in.AllowedModels) == 0 {
		return l, badRequest(`allowed_models is required: list at least one model, or ["*"] for any`)
	}
	if in.RateLimits == nil || in.RateLimits.RPM == nil || in.RateLimits.TPM == nil {
		return l, badRequest("rate_limits.rpm and rate_limits.tpm are required: 0 means no limit")
	}
	l.allow, l.rpm, l.tpm = in.AllowedModels, *in.RateLimits.RPM, *in.RateLimits.TPM
	l.unlimited = in.UnlimitedBudget != nil && *in.UnlimitedBudget
	// Neither is checked in save: a shared budget may stand in.
	if (l.unlimited && in.Budgets != nil) || (in.Budgets != nil && len(in.Budgets) == 0) {
		return l, badRequest(budgetRule)
	}
	var err error
	if l.budgets, err = budgetRows(store.ScopeKey, in.Budgets); err != nil {
		return l, err
	}
	l.budgetIDs = in.BudgetIDs
	body, err := l.policyBody(nil)
	if err != nil {
		return l, err
	}
	if err := policy.Validate(body); err != nil {
		return l, badRequest(err.Error()) // never echoes body content
	}
	return l, nil
}

const budgetRule = "set exactly one of budgets (at least one) or unlimited_budget: true, or attach a shared budget that counts every provider"

// budgetRows validates a list of period limits. The rows have no ScopeID yet.
func budgetRows(scope store.ScopeType, in []budgetInput) ([]store.Budget, error) {
	var out []store.Budget
	for _, b := range in {
		period := store.Period(b.Period)
		if !period.Valid() {
			return nil, badRequest("period must be daily, weekly, monthly or total")
		}
		if slices.ContainsFunc(out, func(x store.Budget) bool { return x.Period == period }) {
			return nil, badRequest("budgets may list each period once")
		}
		nano, err := limitNanoUSD(b.LimitUSD)
		if err != nil {
			return nil, err
		}
		out = append(out, store.Budget{ScopeType: scope, Period: period, LimitNanoUSD: nano})
	}
	return out, nil
}

// policyBody is the key policy old with these limits set. Other fields are kept.
func (l keyLimits) policyBody(old json.RawMessage) (json.RawMessage, error) {
	fields := map[string]any{}
	if len(old) > 0 {
		var kept map[string]json.RawMessage
		if err := json.Unmarshal(old, &kept); err != nil {
			return nil, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
		for k, v := range kept {
			fields[k] = v
		}
	}
	fields["allow"] = l.allow
	rate := map[string]int64{"rpm": l.rpm, "tpm": l.tpm}
	// The limits input does not carry max_parallel: keep the stored one.
	if prev, err := policy.Parse(old); err == nil && prev.RateLimits != nil && prev.RateLimits.MaxParallel != nil {
		rate["max_parallel"] = *prev.RateLimits.MaxParallel
	}
	fields["rate_limits"] = rate
	delete(fields, "unlimited_budget")
	if l.unlimited {
		fields["unlimited_budget"] = true
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, badRequest("request body is not valid JSON")
	}
	return body, nil
}

// save writes the policy and replaces the budgets of a key. Spend recorded for
// a period that stays is kept. It must run inside a transaction.
func (l keyLimits) save(ctx context.Context, tx store.Store, keyID string) error {
	orgID := principalFrom(ctx).User.OrgID
	if l.budgetIDs != nil {
		ids, err := checkBudgetIDs(ctx, tx, orgID, l.budgetIDs)
		if err != nil {
			return err
		}
		if err := tx.SetKeySharedBudgets(ctx, keyID, ids); err != nil {
			return mapStoreError(opWrite, err)
		}
	}
	if !l.unlimited && len(l.budgets) == 0 {
		shared, err := sharedByKey(ctx, tx, orgID)
		if err != nil {
			return err
		}
		if !shared[keyID].covers {
			return badRequest(budgetRule)
		}
	}
	old, err := keyPolicyBody(ctx, tx, keyID)
	if err != nil {
		return err
	}
	body, err := l.policyBody(old)
	if err != nil {
		return err
	}
	if _, err := tx.UpsertPolicy(ctx, store.ScopeKey, keyID, body); err != nil {
		return mapStoreError(opWrite, err)
	}
	for _, p := range budgetPeriods {
		if slices.ContainsFunc(l.budgets, func(b store.Budget) bool { return b.Period == p }) {
			continue
		}
		if err := tx.DeleteBudget(ctx, store.ScopeKey, keyID, p); err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opDelete, err)
		}
	}
	for _, b := range l.budgets {
		b.ScopeID = keyID
		if _, err := tx.UpsertBudget(ctx, b); err != nil {
			return mapStoreError(opWrite, err)
		}
	}
	return nil
}

// putKeyLimits replaces a key's model, rate and budget limits in one
// transaction. The key string and expiry do not change.
func (a *api) putKeyLimits(w http.ResponseWriter, r *http.Request) error {
	var req limitsInput
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	limits, err := req.check()
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out keyDTO
	err = a.st.InTx(ctx, func(tx store.Store) error {
		k, err := a.orgKey(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if k.PolicyID != nil {
			return errOnPolicy
		}
		if err := limits.save(ctx, tx, k.ID); err != nil {
			return err
		}
		out, err = keyResponse(ctx, tx, k)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func limitNanoUSD(usd *float64) (int64, error) {
	if usd == nil || *usd < 0 || *usd > maxBudgetUSD {
		return 0, badRequest("limit_usd must be a number from 0 to 1000000000")
	}
	return int64(math.Round(*usd * nanoPerUSD)), nil
}

type budgetDTO struct {
	Period   string  `json:"period"`
	LimitUSD float64 `json:"limit_usd"`
	// SpentUSD is the last persisted spend, which can trail live spend.
	SpentUSD float64    `json:"spent_usd"`
	ResetAt  *time.Time `json:"reset_at"`
}

func toBudgetDTO(b store.Budget) budgetDTO {
	d := budgetDTO{Period: string(b.Period), LimitUSD: float64(b.LimitNanoUSD) / nanoPerUSD,
		SpentUSD: float64(b.SpentNanoUSD) / nanoPerUSD}
	if !b.ResetAt.IsZero() {
		t := b.ResetAt.UTC()
		d.ResetAt = &t
	}
	return d
}

func (a *api) listKeyBudgets(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	budgets, err := keyBudgets(ctx, a.st, k.ID)
	if err != nil {
		return err
	}
	out := []budgetDTO{}
	for _, b := range budgets {
		out = append(out, toBudgetDTO(b))
	}
	writeJSON(w, http.StatusOK, struct {
		Data []budgetDTO `json:"data"`
	}{out})
	return nil
}

type budgetPutRequest struct {
	LimitUSD *float64 `json:"limit_usd"`
}

// putKeyBudget sets one period's limit. Spend already recorded is kept.
func (a *api) putKeyBudget(w http.ResponseWriter, r *http.Request) error {
	var req budgetPutRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	period := store.Period(r.PathValue("period"))
	if !period.Valid() {
		return badRequest("period must be daily, weekly, monthly or total")
	}
	nano, err := limitNanoUSD(req.LimitUSD)
	if err != nil {
		return err
	}
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if k.PolicyID != nil {
		return errOnPolicy
	}
	b, err := a.st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeKey, ScopeID: k.ID, Period: period,
		LimitNanoUSD: nano})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, toBudgetDTO(b))
	return nil
}

func (a *api) deleteKeyBudget(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if k.PolicyID != nil {
		return errOnPolicy
	}
	period := store.Period(r.PathValue("period"))
	if !period.Valid() {
		return notFound()
	}
	// The last budget stays unless the key's policy says it has none on
	// purpose. Returning an error rolls the delete back.
	err = a.st.InTx(ctx, func(tx store.Store) error {
		if err := tx.DeleteBudget(ctx, store.ScopeKey, k.ID, period); err != nil {
			return mapStoreError(opDelete, err)
		}
		budgeted, err := keyHasBudget(ctx, tx, k.ID)
		if err != nil || budgeted {
			return err
		}
		body, err := keyPolicyBody(ctx, tx, k.ID)
		if err != nil {
			return err
		}
		if b, err := policy.Parse(body); err != nil || !unlimited(b) {
			return badRequest("cannot delete the last budget: set unlimited_budget first")
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
