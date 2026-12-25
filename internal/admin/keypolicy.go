package admin

import (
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
var policyKeys = []string{"allow", "deny", "required_metadata", "rate_limits", "budget_enforcement", "default_output_reservation", "tracing", "zero_retention"}

// getKeyPolicy returns the key-scope policy body, {} when there is none.
func (a *api) getKeyPolicy(w http.ResponseWriter, r *http.Request) error {
	k, err := a.orgKey(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.getPolicy(w, r, store.ScopeKey, k.ID)
}

// putKeyPolicy replaces the key-scope policy. {} removes it.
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
// names; {} removes it.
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
	if err := policy.Validate(body); err != nil {
		return badRequest(err.Error()) // never echoes body content
	}
	ctx := r.Context()
	id, err := owner()
	if err != nil {
		return err
	}
	if len(req) == 0 {
		if err := a.st.DeletePolicy(ctx, scope, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			return mapStoreError(opDelete, err)
		}
	} else if _, err := a.st.UpsertPolicy(ctx, scope, id, body); err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, json.RawMessage(body))
	return nil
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
	out := []budgetDTO{}
	for _, p := range []store.Period{store.PeriodDaily, store.PeriodWeekly, store.PeriodMonthly, store.PeriodTotal} {
		b, err := a.st.GetBudget(ctx, store.ScopeKey, k.ID, p)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return mapStoreError(opRead, err)
		}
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
	if req.LimitUSD == nil || *req.LimitUSD < 0 || *req.LimitUSD > maxBudgetUSD {
		return badRequest("limit_usd must be a number from 0 to 1000000000")
	}
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	b, err := a.st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeKey, ScopeID: k.ID, Period: period,
		LimitNanoUSD: int64(math.Round(*req.LimitUSD * nanoPerUSD))})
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
	period := store.Period(r.PathValue("period"))
	if !period.Valid() {
		return notFound()
	}
	if err := a.st.DeleteBudget(ctx, store.ScopeKey, k.ID, period); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
