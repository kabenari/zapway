package admin

import (
	"context"
	"errors"
	"net/http"

	"github.com/zapway/zapway/internal/store"
)

// Organisation and team budgets. Unlike a key's, they are optional: with none
// set the scope adds no spend limit, so the last one can always be removed.

// budgetOwner resolves the scope id of a budget route, refusing a caller who
// may not see it.
type budgetOwner func(*http.Request) (string, error)

func (a *api) orgBudgetOwner(r *http.Request) (string, error) {
	return principalFrom(r.Context()).User.OrgID, nil
}

func (a *api) teamBudgetOwner(r *http.Request) (string, error) {
	t, err := a.orgTeam(r.Context(), a.st, r.PathValue("id"))
	return t.ID, err
}

func (a *api) listOrgBudgets(w http.ResponseWriter, r *http.Request) error {
	return a.listBudgets(w, r, store.ScopeOrg, a.orgBudgetOwner)
}

func (a *api) putOrgBudget(w http.ResponseWriter, r *http.Request) error {
	return a.putBudget(w, r, store.ScopeOrg, a.orgBudgetOwner)
}

func (a *api) deleteOrgBudget(w http.ResponseWriter, r *http.Request) error {
	return a.deleteBudget(w, r, store.ScopeOrg, a.orgBudgetOwner)
}

func (a *api) listTeamBudgets(w http.ResponseWriter, r *http.Request) error {
	return a.listBudgets(w, r, store.ScopeTeam, a.teamBudgetOwner)
}

func (a *api) putTeamBudget(w http.ResponseWriter, r *http.Request) error {
	return a.putBudget(w, r, store.ScopeTeam, a.teamBudgetOwner)
}

func (a *api) deleteTeamBudget(w http.ResponseWriter, r *http.Request) error {
	return a.deleteBudget(w, r, store.ScopeTeam, a.teamBudgetOwner)
}

// scopeBudgets returns a scope's budget rows in period order.
func scopeBudgets(ctx context.Context, st store.Store, scope store.ScopeType, id string) ([]store.Budget, error) {
	var out []store.Budget
	for _, p := range budgetPeriods {
		b, err := st.GetBudget(ctx, scope, id, p)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, mapStoreError(opRead, err)
		}
		out = append(out, b)
	}
	return out, nil
}

func (a *api) listBudgets(w http.ResponseWriter, r *http.Request, scope store.ScopeType, owner budgetOwner) error {
	id, err := owner(r)
	if err != nil {
		return err
	}
	budgets, err := scopeBudgets(r.Context(), a.st, scope, id)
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

// putBudget sets one period's limit. Spend already recorded is kept.
func (a *api) putBudget(w http.ResponseWriter, r *http.Request, scope store.ScopeType, owner budgetOwner) error {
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
	id, err := owner(r)
	if err != nil {
		return err
	}
	b, err := a.st.UpsertBudget(r.Context(), store.Budget{ScopeType: scope, ScopeID: id, Period: period, LimitNanoUSD: nano})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusOK, toBudgetDTO(b))
	return nil
}

func (a *api) deleteBudget(w http.ResponseWriter, r *http.Request, scope store.ScopeType, owner budgetOwner) error {
	id, err := owner(r)
	if err != nil {
		return err
	}
	period := store.Period(r.PathValue("period"))
	if !period.Valid() {
		return notFound()
	}
	if err := a.st.DeleteBudget(r.Context(), scope, id, period); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
