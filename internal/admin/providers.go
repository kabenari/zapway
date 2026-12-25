package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	maxSettingsBytes = 16 << 10
	maxBaseURLLen    = 2048
	maxLabelLen      = 120
	// settingsAuthMode is the reserved settings key that selects the auth
	// mode. It is the same key internal/dataplane/targets.go reads.
	settingsAuthMode = "auth_mode"
	slugHint         = "slug must be 1-63 characters of a-z, 0-9, '.', '_' or '-', start with a letter or digit, and contain no '/'"
)

// orgProvider loads a provider and reports one in another org as not found.
func (a *api) orgProvider(ctx context.Context, st store.Store, id string) (store.Provider, error) {
	p, err := st.GetProvider(ctx, id)
	if err != nil {
		return store.Provider{}, mapStoreError(opRead, err)
	}
	if p.OrgID != principalFrom(ctx).User.OrgID {
		return store.Provider{}, notFound()
	}
	return p, nil
}

func (a *api) listProviderTypes(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, struct {
		Data []provider.Manifest `json:"data"`
	}{Data: a.reg.Manifests()})
	return nil
}

func (a *api) listProviders(w http.ResponseWriter, r *http.Request) error {
	items, err := a.st.ListProviders(r.Context(), principalFrom(r.Context()).User.OrgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(items, func(p store.Provider) string { return p.ID }, r.URL.Query(),
		func(p store.Provider) any { return toProviderDTO(p) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getProvider(w http.ResponseWriter, r *http.Request) error {
	p, err := a.orgProvider(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toProviderDTO(p))
	return nil
}

type providerCreateRequest struct {
	Slug     string          `json:"slug"`
	Type     string          `json:"type"`
	Name     string          `json:"name"`
	BaseURL  string          `json:"base_url"`
	Settings json.RawMessage `json:"settings"`
	Enabled  *bool           `json:"enabled"`
}

func (a *api) createProvider(w http.ResponseWriter, r *http.Request) error {
	var req providerCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := store.ValidateSlug(req.Slug); err != nil {
		return badRequest(slugHint)
	}
	name := req.Name
	if name == "" {
		name = req.Slug
	}
	if !validLabel(name, maxLabelLen) {
		return badRequest("name must be at most 120 characters without control characters")
	}
	settings, err := a.validateProvider(req.Type, req.Slug, req.BaseURL, req.Settings)
	if err != nil {
		return err
	}
	enabled := req.Enabled == nil || *req.Enabled
	p, err := a.st.CreateProvider(r.Context(), store.Provider{
		OrgID: principalFrom(r.Context()).User.OrgID, Slug: req.Slug, Type: req.Type, Name: name,
		BaseURL: req.BaseURL, Settings: settings, Enabled: enabled,
	})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toProviderDTO(p))
	return nil
}

type providerPatchRequest struct {
	// Slug and Type are accepted only to be refused with a clear message.
	Slug     *string         `json:"slug"`
	Type     *string         `json:"type"`
	Name     *string         `json:"name"`
	BaseURL  *string         `json:"base_url"`
	Settings json.RawMessage `json:"settings"`
	Enabled  *bool           `json:"enabled"`
}

func (a *api) updateProvider(w http.ResponseWriter, r *http.Request) error {
	var req providerPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Slug != nil || req.Type != nil {
		return badRequest("slug and type are immutable")
	}
	ctx := r.Context()
	var out store.Provider
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, err := a.orgProvider(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if req.Name != nil {
			if *req.Name == "" || !validLabel(*req.Name, maxLabelLen) {
				return badRequest("name must be 1-120 characters without control characters")
			}
			cur.Name = *req.Name
		}
		if req.BaseURL != nil {
			cur.BaseURL = *req.BaseURL
		}
		if req.Settings != nil {
			cur.Settings = req.Settings
		}
		if req.Enabled != nil {
			cur.Enabled = *req.Enabled
		}
		if cur.Settings, err = a.validateProvider(cur.Type, cur.Slug, cur.BaseURL, cur.Settings); err != nil {
			return err
		}
		out, err = tx.UpdateProvider(ctx, cur)
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toProviderDTO(out))
	return nil
}

func (a *api) deleteProvider(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteProvider(ctx, p.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// validateProvider checks a provider's type, base URL and settings, then dry
// runs the adapter's Init with no credentials (Init makes no network call by
// contract). It returns the settings to store: "{}" when none were given.
func (a *api) validateProvider(typ, slug, baseURL string, raw json.RawMessage) (json.RawMessage, error) {
	manifest, ok := a.reg.Manifest(typ)
	if !ok {
		return nil, apiError{Status: http.StatusBadRequest, Code: codeUnknownProviderType, Message: "unknown provider type"}
	}
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || len(baseURL) > maxBaseURLLen || (u.Scheme != "http" && u.Scheme != "https") ||
			u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return nil, badRequest("base_url must be an absolute http(s) URL without credentials, query or fragment")
		}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if len(raw) > maxSettingsBytes {
		return nil, badRequest("settings must be at most 16 KiB")
	}
	var kv map[string]json.RawMessage
	if err := json.Unmarshal(raw, &kv); err != nil || kv == nil {
		return nil, badRequest("settings must be a JSON object")
	}

	cfg := provider.Config{Slug: slug, BaseURL: baseURL}
	if v, ok := kv[settingsAuthMode]; ok {
		var mode string
		if err := json.Unmarshal(v, &mode); err != nil {
			return nil, badRequest("settings auth_mode must be a string")
		}
		if _, ok := manifest.Mode(mode); !ok {
			return nil, badRequest("settings auth_mode is not supported by this provider type")
		}
		cfg.AuthMode = mode
		delete(kv, settingsAuthMode)
	}
	for _, m := range manifest.AuthModes {
		for _, f := range m.Fields {
			if _, present := kv[f.Name]; present && f.Secret {
				return nil, badRequest("settings key " + `"` + f.Name + `"` + " is a secret field: store it as a credential")
			}
		}
	}
	if len(kv) > 0 {
		b, err := json.Marshal(kv)
		if err != nil {
			return nil, badRequest("settings must be a JSON object")
		}
		cfg.Settings = b
	}

	p, err := a.reg.New(typ)
	if err != nil {
		return nil, apiError{Status: http.StatusBadRequest, Code: codeUnknownProviderType, Message: "unknown provider type", Err: err}
	}
	if err := p.Init(cfg, provider.StaticPool()); err != nil {
		if errors.Is(err, provider.ErrInvalidConfig) {
			return nil, apiError{Status: http.StatusBadRequest, Code: codeInvalidProviderCfg, Message: err.Error(), Err: err}
		}
		return nil, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	return raw, nil
}
