package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/store"
)

type aliasDTO struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	ConfigID  string    `json:"config_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func toAliasDTO(a store.Alias) aliasDTO {
	return aliasDTO{ID: a.ID, Name: a.Name, ConfigID: a.ConfigID, CreatedAt: a.CreatedAt.UTC(), UpdatedAt: a.UpdatedAt.UTC()}
}

// orgAlias loads an alias and reports one in another org as not found.
func (a *api) orgAlias(ctx context.Context, st store.Store, id string) (store.Alias, error) {
	al, err := st.GetAlias(ctx, id)
	if err != nil {
		return store.Alias{}, mapStoreError(opRead, err)
	}
	if al.OrgID != principalFrom(ctx).User.OrgID {
		return store.Alias{}, notFound()
	}
	return al, nil
}

// checkAliasTarget verifies the config exists in the actor's org.
func (a *api) checkAliasTarget(ctx context.Context, st store.Store, configID string) error {
	c, err := st.GetConfig(ctx, configID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && c.OrgID != principalFrom(ctx).User.OrgID) {
		return invalidReference("config_id does not refer to an existing resource")
	}
	if err != nil {
		return mapStoreError(opRead, err)
	}
	return nil
}

const aliasNameHint = "name must be 1-63 characters of a-z, 0-9, '.', '_' or '-', start with a letter or digit, and contain no '/'"

func (a *api) listAliases(w http.ResponseWriter, r *http.Request) error {
	items, err := a.st.ListAliases(r.Context(), principalFrom(r.Context()).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(items, func(x store.Alias) string { return x.ID }, r.URL.Query(),
		func(x store.Alias) any { return toAliasDTO(x) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

type aliasCreateRequest struct {
	Name     string `json:"name"`
	ConfigID string `json:"config_id"`
}

func (a *api) createAlias(w http.ResponseWriter, r *http.Request) error {
	var req aliasCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if store.ValidateSlug(req.Name) != nil {
		return badRequest(aliasNameHint)
	}
	ctx := r.Context()
	if err := a.checkAliasTarget(ctx, a.st, req.ConfigID); err != nil {
		return err
	}
	al, err := a.st.CreateAlias(ctx, store.Alias{OrgID: principalFrom(ctx).User.OrgID, Name: req.Name, ConfigID: req.ConfigID})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toAliasDTO(al))
	return nil
}

type aliasPatchRequest struct {
	Name     *string `json:"name"`
	ConfigID *string `json:"config_id"`
}

func (a *api) updateAlias(w http.ResponseWriter, r *http.Request) error {
	var req aliasPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil && store.ValidateSlug(*req.Name) != nil {
		return badRequest(aliasNameHint)
	}
	ctx := r.Context()
	var out store.Alias
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgAlias(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if req.Name != nil {
			cur.Name = *req.Name
		}
		if req.ConfigID != nil {
			if err := a.checkAliasTarget(ctx, tx, *req.ConfigID); err != nil {
				return err
			}
			cur.ConfigID = *req.ConfigID
		}
		if out, err = tx.UpdateAlias(ctx, cur); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toAliasDTO(out))
	return nil
}

func (a *api) deleteAlias(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	al, err := a.orgAlias(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteAlias(ctx, al.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
