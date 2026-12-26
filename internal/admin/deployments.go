package admin

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/store"
)

// A model deployment is a public model name backed by one or more
// "provider/model" deployments. It is stored as an alias pointing at a
// round-robin config, so the data plane needs nothing of its own for it. Its id
// is the alias id.

type deploymentDTO struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	ConfigID    string              `json:"config_id"`
	Deployments []router.Deployment `json:"deployments"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

func toDeploymentDTO(al store.Alias, d []router.Deployment) deploymentDTO {
	return deploymentDTO{ID: al.ID, Name: al.Name, ConfigID: al.ConfigID, Deployments: d,
		CreatedAt: al.CreatedAt.UTC(), UpdatedAt: al.UpdatedAt.UTC()}
}

// deploymentConfigName is the name of the config written for a model.
func deploymentConfigName(model string) string { return "model: " + model }

type deploymentInput struct {
	Model  string   `json:"model"`
	Weight *float64 `json:"weight"`
}

// checkDeployments validates the deployments of one model against the models of
// the actor's org. A missing weight is 1.
func (a *api) checkDeployments(ctx context.Context, st store.Store, in []deploymentInput) ([]router.Deployment, error) {
	if len(in) == 0 || len(in) > router.MaxDeployments {
		return nil, badRequest(fmt.Sprintf("deployments must hold 1 to %d entries", router.MaxDeployments))
	}
	provs, err := st.ListProviders(ctx, principalFrom(ctx).User.OrgID)
	if err != nil {
		return nil, mapStoreError(opRead, err)
	}
	known := map[string]bool{}
	for _, p := range provs {
		ms, err := st.ListModels(ctx, p.ID)
		if err != nil {
			return nil, mapStoreError(opRead, err)
		}
		for _, m := range ms {
			known[p.Slug+"/"+m.Name] = true
		}
	}
	out := make([]router.Deployment, 0, len(in))
	positive := false
	for i, d := range in {
		if !known[d.Model] {
			return nil, invalidReference(fmt.Sprintf("deployments[%d].model does not refer to an existing model", i))
		}
		if slices.ContainsFunc(out, func(x router.Deployment) bool { return x.Model == d.Model }) {
			return nil, badRequest(fmt.Sprintf("deployments[%d].model is listed twice", i))
		}
		w := 1.0
		if d.Weight != nil {
			w = *d.Weight
		}
		if w < 0 || w > 1000 {
			return nil, badRequest(fmt.Sprintf("deployments[%d].weight must be 0 to 1000", i))
		}
		positive = positive || w > 0
		out = append(out, router.Deployment{Model: d.Model, Weight: w})
	}
	if !positive {
		return nil, badRequest("at least one deployment needs a weight above 0")
	}
	return out, nil
}

// orgDeployment loads a model deployment of the actor's org. An alias that
// points at any other kind of config is not found here.
func (a *api) orgDeployment(ctx context.Context, st store.Store, id string) (store.Alias, store.Config, []router.Deployment, error) {
	al, err := a.orgAlias(ctx, st, id)
	if err != nil {
		return store.Alias{}, store.Config{}, nil, err
	}
	c, err := a.orgConfig(ctx, st, al.ConfigID)
	if err != nil {
		return store.Alias{}, store.Config{}, nil, err
	}
	d, ok := router.Deployments(c.Body)
	if !ok {
		return store.Alias{}, store.Config{}, nil, notFound()
	}
	return al, c, d, nil
}

func (a *api) listDeployments(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	aliases, err := a.st.ListAliases(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	configs, err := a.st.ListConfigs(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	byConfig := make(map[string][]router.Deployment, len(configs))
	for _, c := range configs {
		if d, ok := router.Deployments(c.Body); ok {
			byConfig[c.ID] = d
		}
	}
	aliases = slices.DeleteFunc(aliases, func(al store.Alias) bool { return byConfig[al.ConfigID] == nil })
	page, err := paginate(aliases, func(x store.Alias) string { return x.ID }, r.URL.Query(),
		func(x store.Alias) any { return toDeploymentDTO(x, byConfig[x.ConfigID]) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

type deploymentCreateRequest struct {
	Name        string            `json:"name"`
	Deployments []deploymentInput `json:"deployments"`
}

func (a *api) createDeployment(w http.ResponseWriter, r *http.Request) error {
	var req deploymentCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if store.ValidateSlug(req.Name) != nil {
		return badRequest(aliasNameHint)
	}
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	var (
		al store.Alias
		d  []router.Deployment
	)
	err := a.st.InTx(ctx, func(tx store.Store) error {
		var err error
		if d, err = a.checkDeployments(ctx, tx, req.Deployments); err != nil {
			return err
		}
		body, err := router.DeploymentBody(nil, d)
		if err != nil {
			return badRequest("the deployments do not form a valid routing config")
		}
		c, err := tx.CreateConfig(ctx, store.Config{OrgID: orgID, Name: deploymentConfigName(req.Name), Body: body})
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		if al, err = tx.CreateAlias(ctx, store.Alias{OrgID: orgID, Name: req.Name, ConfigID: c.ID}); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, toDeploymentDTO(al, d))
	return nil
}

type deploymentPatchRequest struct {
	Name        *string           `json:"name"`
	Deployments []deploymentInput `json:"deployments"`
}

func (a *api) updateDeployment(w http.ResponseWriter, r *http.Request) error {
	var req deploymentPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil && store.ValidateSlug(*req.Name) != nil {
		return badRequest(aliasNameHint)
	}
	ctx := r.Context()
	var (
		out store.Alias
		d   []router.Deployment
	)
	err := a.st.InTx(ctx, func(tx store.Store) error {
		al, c, cur, err := a.orgDeployment(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		d = cur
		changed := false
		if req.Deployments != nil {
			if d, err = a.checkDeployments(ctx, tx, req.Deployments); err != nil {
				return err
			}
			if c.Body, err = router.DeploymentBody(c.Body, d); err != nil {
				return badRequest("the deployments do not form a valid routing config")
			}
			changed = true
		}
		if req.Name != nil && *req.Name != al.Name {
			// A config the admin renamed keeps its name.
			if c.Name == deploymentConfigName(al.Name) {
				c.Name = deploymentConfigName(*req.Name)
				changed = true
			}
			al.Name = *req.Name
		}
		if changed {
			if _, err = tx.UpdateConfig(ctx, c); err != nil {
				return mapStoreError(opWrite, err)
			}
		}
		if out, err = tx.UpdateAlias(ctx, al); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toDeploymentDTO(out, d))
	return nil
}

// deleteDeployment removes the name, and its config unless a key or another
// alias still routes through it.
func (a *api) deleteDeployment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	err := a.st.InTx(ctx, func(tx store.Store) error {
		al, c, _, err := a.orgDeployment(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := tx.DeleteAlias(ctx, al.ID); err != nil {
			return mapStoreError(opDelete, err)
		}
		used, err := configInUse(ctx, tx, c)
		if err != nil || used {
			return err
		}
		if err := tx.DeleteConfig(ctx, c.ID); err != nil {
			return mapStoreError(opDelete, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func configInUse(ctx context.Context, st store.Store, c store.Config) (bool, error) {
	aliases, err := st.ListAliases(ctx, c.OrgID)
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	if slices.ContainsFunc(aliases, func(al store.Alias) bool { return al.ConfigID == c.ID }) {
		return true, nil
	}
	keys, err := st.ListVirtualKeys(ctx, c.OrgID)
	if err != nil {
		return false, mapStoreError(opRead, err)
	}
	return slices.ContainsFunc(keys, func(k store.VirtualKey) bool { return k.ConfigID != nil && *k.ConfigID == c.ID }), nil
}
