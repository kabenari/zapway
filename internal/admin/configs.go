package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/store"
)

type configDTO struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Body      json.RawMessage `json:"body"`
	Version   int             `json:"version"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

func toConfigDTO(c store.Config) configDTO {
	return configDTO{ID: c.ID, Name: c.Name, Body: orRaw(c.Body, "{}"), Version: c.Version,
		CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC()}
}

// orgConfig loads a config and reports one in another org as not found.
func (a *api) orgConfig(ctx context.Context, st store.Store, id string) (store.Config, error) {
	c, err := st.GetConfig(ctx, id)
	if err != nil {
		return store.Config{}, mapStoreError(opRead, err)
	}
	if c.OrgID != principalFrom(ctx).User.OrgID {
		return store.Config{}, notFound()
	}
	return c, nil
}

func checkConfigName(s string) error {
	if s == "" || !validLabel(s, maxLabelLen) {
		return badRequest("name must be 1-120 characters without control characters")
	}
	return nil
}

// checkConfigBody validates a routing config with the router's own parser, so
// the API and the data plane never disagree. The error names a field path and
// a fixed reason, never body content.
func checkConfigBody(raw json.RawMessage) (json.RawMessage, error) {
	if err := router.Validate(raw); err != nil {
		var ce *router.ConfigError
		if errors.As(err, &ce) {
			msg := ce.Reason
			if ce.Path != "" {
				msg = ce.Path + ": " + msg
			}
			return nil, badRequest("body: " + msg)
		}
		return nil, badRequest("body is not a valid routing config")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, badRequest("body is not valid JSON")
	}
	return buf.Bytes(), nil
}

func (a *api) listConfigs(w http.ResponseWriter, r *http.Request) error {
	items, err := a.st.ListConfigs(r.Context(), principalFrom(r.Context()).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(items, func(c store.Config) string { return c.ID }, r.URL.Query(),
		func(c store.Config) any { return toConfigDTO(c) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getConfig(w http.ResponseWriter, r *http.Request) error {
	c, err := a.orgConfig(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toConfigDTO(c))
	return nil
}

type configCreateRequest struct {
	Name string          `json:"name"`
	Body json.RawMessage `json:"body"`
}

func (a *api) createConfig(w http.ResponseWriter, r *http.Request) error {
	var req configCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkConfigName(req.Name); err != nil {
		return err
	}
	body, err := checkConfigBody(req.Body)
	if err != nil {
		return err
	}
	c, err := a.st.CreateConfig(r.Context(), store.Config{OrgID: principalFrom(r.Context()).User.OrgID, Name: req.Name, Body: body})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toConfigDTO(c))
	return nil
}

type configPatchRequest struct {
	Name *string         `json:"name"`
	Body json.RawMessage `json:"body"`
}

func (a *api) updateConfig(w http.ResponseWriter, r *http.Request) error {
	var req configPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Name != nil {
		if err := checkConfigName(*req.Name); err != nil {
			return err
		}
	}
	var body json.RawMessage
	if req.Body != nil {
		var err error
		if body, err = checkConfigBody(req.Body); err != nil {
			return err
		}
	}
	ctx := r.Context()
	var out store.Config
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgConfig(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if req.Name != nil {
			cur.Name = *req.Name
		}
		if body != nil {
			cur.Body = body
		}
		if out, err = tx.UpdateConfig(ctx, cur); err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toConfigDTO(out))
	return nil
}

func (a *api) deleteConfig(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	c, err := a.orgConfig(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteConfig(ctx, c.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
