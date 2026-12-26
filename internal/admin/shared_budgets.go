package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Shared budgets: a named limit, optionally for one provider only, that any
// number of keys draw from. Keys attach to one through their budget_ids field.

const maxKeySharedBudgets = 20

type sharedBudgetDTO struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	ProviderID *string     `json:"provider_id"`
	Budgets    []budgetDTO `json:"budgets"`
	KeyCount   int         `json:"key_count"`
	CreatedAt  time.Time   `json:"created_at"`
	UpdatedAt  time.Time   `json:"updated_at"`
}

// keyShared is what the shared budgets of one key amount to.
type keyShared struct {
	ids []string
	// covers is true when one of them counts every provider, so it states the
	// key's budget.
	covers bool
}

// sharedByKey reads every key's shared budgets in the org.
func sharedByKey(ctx context.Context, st store.Store, orgID string) (map[string]keyShared, error) {
	budgets, err := st.ListSharedBudgets(ctx, orgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	everyProvider := make(map[string]bool, len(budgets))
	for _, b := range budgets {
		everyProvider[b.ID] = b.ProviderID == nil
	}
	attached, err := st.ListSharedBudgetAttachments(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	out := map[string]keyShared{}
	for _, at := range attached {
		covers, ok := everyProvider[at.BudgetID]
		if !ok {
			continue // another org's
		}
		k := out[at.KeyID]
		k.ids, k.covers = append(k.ids, at.BudgetID), k.covers || covers
		out[at.KeyID] = k
	}
	return out, nil
}

// checkBudgetIDs verifies the ids name shared budgets of the org and returns
// them without repeats.
func checkBudgetIDs(ctx context.Context, st store.Store, orgID string, ids []string) ([]string, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > maxKeySharedBudgets {
		return nil, badRequest("budget_ids may name at most 20 budgets")
	}
	for _, id := range ids {
		b, err := st.GetSharedBudget(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound), err == nil && b.OrgID != orgID:
			return nil, invalidReference("budget_ids does not refer to existing budgets")
		case err != nil:
			return nil, mapStoreError(opRead, err)
		}
	}
	return ids, nil
}

func (a *api) orgSharedBudget(ctx context.Context, st store.Store, id string) (store.SharedBudget, error) {
	b, err := st.GetSharedBudget(ctx, id)
	if err != nil {
		return store.SharedBudget{}, mapStoreError(opRead, err)
	}
	if b.OrgID != principalFrom(ctx).User.OrgID {
		return store.SharedBudget{}, notFound()
	}
	return b, nil
}

func sharedResponse(ctx context.Context, st store.Store, b store.SharedBudget, keys int) (sharedBudgetDTO, error) {
	rows, err := scopeBudgets(ctx, st, store.ScopeShared, b.ID)
	if err != nil {
		return sharedBudgetDTO{}, err
	}
	out := sharedBudgetDTO{ID: b.ID, Name: b.Name, ProviderID: b.ProviderID, Budgets: []budgetDTO{}, KeyCount: keys,
		CreatedAt: b.CreatedAt.UTC(), UpdatedAt: b.UpdatedAt.UTC()}
	for _, r := range rows {
		out.Budgets = append(out.Budgets, toBudgetDTO(r))
	}
	return out, nil
}

// keyCounts counts the keys of each shared budget.
func keyCounts(ctx context.Context, st store.Store) (map[string]int, error) {
	attached, err := st.ListSharedBudgetAttachments(ctx)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	out := map[string]int{}
	for _, at := range attached {
		out[at.BudgetID]++
	}
	return out, nil
}

func (a *api) listSharedBudgets(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	items, err := a.st.ListSharedBudgets(ctx, principalFrom(ctx).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	counts, err := keyCounts(ctx, a.st)
	if err != nil {
		return err
	}
	page, err := paginate(items, func(b store.SharedBudget) string { return b.ID }, r.URL.Query(),
		func(b store.SharedBudget) any {
			d, rerr := sharedResponse(ctx, a.st, b, counts[b.ID])
			err = errors.Join(err, rerr)
			return d
		})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getSharedBudget(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	b, err := a.orgSharedBudget(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.writeSharedBudget(ctx, w, http.StatusOK, b)
}

func (a *api) writeSharedBudget(ctx context.Context, w http.ResponseWriter, status int, b store.SharedBudget) error {
	counts, err := keyCounts(ctx, a.st)
	if err != nil {
		return err
	}
	out, err := sharedResponse(ctx, a.st, b, counts[b.ID])
	if err != nil {
		return err
	}
	writeJSON(w, status, out)
	return nil
}

type sharedBudgetCreate struct {
	Name       string        `json:"name"`
	ProviderID *string       `json:"provider_id"`
	Budgets    []budgetInput `json:"budgets"`
}

func checkBudgetName(s string) error {
	if s == "" || !validLabel(s, maxKeyNameLen) {
		return badRequest("name must be 1-120 characters without control characters")
	}
	return nil
}

func (a *api) createSharedBudget(w http.ResponseWriter, r *http.Request) error {
	var req sharedBudgetCreate
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkBudgetName(req.Name); err != nil {
		return err
	}
	if len(req.Budgets) == 0 {
		return badRequest("budgets is required: at least one period and limit")
	}
	rows, err := budgetRows(store.ScopeShared, req.Budgets)
	if err != nil {
		return err
	}
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	var b store.SharedBudget
	err = a.st.InTx(ctx, func(tx store.Store) error {
		if req.ProviderID != nil {
			p, err := tx.GetProvider(ctx, *req.ProviderID)
			switch {
			case errors.Is(err, store.ErrNotFound), err == nil && p.OrgID != orgID:
				return invalidReference("provider_id does not refer to an existing resource")
			case err != nil:
				return mapStoreError(opRead, err)
			}
		}
		var err error
		b, err = tx.CreateSharedBudget(ctx, store.SharedBudget{OrgID: orgID, Name: req.Name, ProviderID: req.ProviderID})
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		for _, row := range rows {
			row.ScopeID = b.ID
			if _, err := tx.UpsertBudget(ctx, row); err != nil {
				return mapStoreError(opWrite, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return a.writeSharedBudget(ctx, w, http.StatusCreated, b)
}

type sharedBudgetPatch struct {
	Name string `json:"name"`
}

func (a *api) updateSharedBudget(w http.ResponseWriter, r *http.Request) error {
	var req sharedBudgetPatch
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkBudgetName(req.Name); err != nil {
		return err
	}
	ctx := r.Context()
	b, err := a.orgSharedBudget(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	b, err = a.st.RenameSharedBudget(ctx, b.ID, req.Name)
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.writeSharedBudget(ctx, w, http.StatusOK, b)
}

// deleteSharedBudget removes a budget no key uses; the store refuses one in use.
func (a *api) deleteSharedBudget(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	b, err := a.orgSharedBudget(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	listed, err := inPolicyBody(ctx, a.st, b.OrgID, b.ID)
	if err != nil {
		return err
	}
	if listed {
		return apiError{Status: http.StatusConflict, Code: codeInUse, Message: "a policy lists this budget"}
	}
	if err := a.st.DeleteSharedBudget(ctx, b.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) sharedBudgetOwner(r *http.Request) (string, error) {
	b, err := a.orgSharedBudget(r.Context(), a.st, r.PathValue("id"))
	return b.ID, err
}

func (a *api) putSharedBudgetPeriod(w http.ResponseWriter, r *http.Request) error {
	return a.putBudget(w, r, store.ScopeShared, a.sharedBudgetOwner)
}

// deleteSharedBudgetPeriod removes one period. The last one stays: a budget
// without any would limit nothing.
func (a *api) deleteSharedBudgetPeriod(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := a.sharedBudgetOwner(r)
	if err != nil {
		return err
	}
	period := store.Period(r.PathValue("period"))
	if !period.Valid() {
		return notFound()
	}
	err = a.st.InTx(ctx, func(tx store.Store) error {
		if err := tx.DeleteBudget(ctx, store.ScopeShared, id, period); err != nil {
			return mapStoreError(opDelete, err)
		}
		rows, err := scopeBudgets(ctx, tx, store.ScopeShared, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return badRequest("cannot delete the last period: delete the budget instead")
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
