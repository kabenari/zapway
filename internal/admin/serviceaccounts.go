package admin

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// A service account is a non-human identity owned by a team. It is not a user:
// it has no password, role or session. Disabling it stops all its keys.

type serviceAccountDTO struct {
	ID        string    `json:"id"`
	TeamID    string    `json:"team_id"`
	Name      string    `json:"name"`
	Disabled  bool      `json:"disabled"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toServiceAccountDTO(s store.ServiceAccount) serviceAccountDTO {
	return serviceAccountDTO{ID: s.ID, TeamID: s.TeamID, Name: s.Name, Disabled: s.Disabled, CreatedBy: s.CreatedBy,
		CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC()}
}

// orgServiceAccount loads an account and reports one in another org, or one of
// a team a member is not in, as not found.
func (a *api) orgServiceAccount(ctx context.Context, st store.Store, id string) (store.ServiceAccount, error) {
	s, err := st.GetServiceAccount(ctx, id)
	if err != nil {
		return store.ServiceAccount{}, mapStoreError(opRead, err)
	}
	u := principalFrom(ctx).User
	if s.OrgID != u.OrgID {
		return store.ServiceAccount{}, notFound()
	}
	if scoped(u) {
		mine, err := userTeamIDs(ctx, st)
		if err != nil {
			return store.ServiceAccount{}, err
		}
		if !mine[s.TeamID] {
			return store.ServiceAccount{}, notFound()
		}
	}
	return s, nil
}

func (a *api) listServiceAccounts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := principalFrom(ctx).User
	items, err := a.st.ListServiceAccounts(ctx, u.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if scoped(u) {
		mine, err := userTeamIDs(ctx, a.st)
		if err != nil {
			return err
		}
		items = slices.DeleteFunc(items, func(s store.ServiceAccount) bool { return !mine[s.TeamID] })
	}
	// Filtered after member scoping, so it cannot widen what a caller sees.
	if team := r.URL.Query().Get("team_id"); team != "" {
		items = slices.DeleteFunc(items, func(s store.ServiceAccount) bool { return s.TeamID != team })
	}
	page, err := paginate(items, func(s store.ServiceAccount) string { return s.ID }, r.URL.Query(),
		func(s store.ServiceAccount) any { return toServiceAccountDTO(s) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getServiceAccount(w http.ResponseWriter, r *http.Request) error {
	s, err := a.orgServiceAccount(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toServiceAccountDTO(s))
	return nil
}

type serviceAccountCreateRequest struct {
	TeamID string `json:"team_id"`
	Name   string `json:"name"`
}

func (a *api) createServiceAccount(w http.ResponseWriter, r *http.Request) error {
	var req serviceAccountCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkUserName(req.Name); err != nil {
		return err
	}
	if req.TeamID == "" {
		return badRequest("team_id is required")
	}
	ctx := r.Context()
	if err := a.checkOwners(ctx, a.st, &req.TeamID, nil, nil); err != nil {
		return err
	}
	actor := principalFrom(ctx).User
	s, err := a.st.CreateServiceAccount(ctx, store.ServiceAccount{OrgID: actor.OrgID, TeamID: req.TeamID, Name: req.Name, CreatedBy: actor.ID})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toServiceAccountDTO(s))
	return nil
}

type serviceAccountPatchRequest struct {
	Name     *string `json:"name"`
	Disabled *bool   `json:"disabled"`
}

func (a *api) updateServiceAccount(w http.ResponseWriter, r *http.Request) error {
	var req serviceAccountPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if err := checkUserName(*req.Name); err != nil {
			return err
		}
	}
	ctx := r.Context()
	var out store.ServiceAccount
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgServiceAccount(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if req.Name != nil {
			cur.Name = *req.Name
		}
		if req.Disabled != nil {
			cur.Disabled = *req.Disabled
		}
		if out, err = tx.UpdateServiceAccount(ctx, cur); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toServiceAccountDTO(out))
	return nil
}

// deleteServiceAccount removes an account. One that still has keys cannot be
// deleted.
func (a *api) deleteServiceAccount(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	s, err := a.orgServiceAccount(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteServiceAccount(ctx, s.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) getServiceAccountPolicy(w http.ResponseWriter, r *http.Request) error {
	s, err := a.orgServiceAccount(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.getPolicy(w, r, store.ScopeServiceAccount, s.ID)
}

func (a *api) putServiceAccountPolicy(w http.ResponseWriter, r *http.Request) error {
	return a.putPolicy(w, r, store.ScopeServiceAccount, func() (string, error) {
		return a.serviceAccountOwner(r)
	})
}

func (a *api) serviceAccountOwner(r *http.Request) (string, error) {
	s, err := a.orgServiceAccount(r.Context(), a.st, r.PathValue("id"))
	return s.ID, err
}

func (a *api) listServiceAccountBudgets(w http.ResponseWriter, r *http.Request) error {
	return a.listBudgets(w, r, store.ScopeServiceAccount, a.serviceAccountOwner)
}

func (a *api) putServiceAccountBudget(w http.ResponseWriter, r *http.Request) error {
	return a.putBudget(w, r, store.ScopeServiceAccount, a.serviceAccountOwner)
}

func (a *api) deleteServiceAccountBudget(w http.ResponseWriter, r *http.Request) error {
	return a.deleteBudget(w, r, store.ScopeServiceAccount, a.serviceAccountOwner)
}
