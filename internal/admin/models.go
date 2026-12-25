package admin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

const (
	maxModelNameLen     = 200
	maxPricingBytes     = 4 << 10
	maxCapabilities     = 32
	maxCapabilityLength = 64
)

// orgModel loads a model and its provider, reporting a model whose provider
// is in another org as not found.
func (a *api) orgModel(ctx context.Context, st store.Store, id string) (store.Model, store.Provider, error) {
	m, err := st.GetModel(ctx, id)
	if err != nil {
		return store.Model{}, store.Provider{}, mapStoreError(opRead, err)
	}
	p, err := a.orgProvider(ctx, st, m.ProviderID)
	if err != nil {
		return store.Model{}, store.Provider{}, err
	}
	return m, p, nil
}

func (a *api) listModels(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	provs, err := a.st.ListProviders(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	if want := r.URL.Query().Get("provider_id"); want != "" {
		provs = slices.DeleteFunc(provs, func(p store.Provider) bool { return p.ID != want })
		if len(provs) == 0 {
			return notFound()
		}
	}
	slugs := make(map[string]string, len(provs))
	var items []store.Model
	for _, p := range provs {
		slugs[p.ID] = p.Slug
		ms, err := a.st.ListModels(ctx, p.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		items = append(items, ms...)
	}
	slices.SortStableFunc(items, func(x, y store.Model) int {
		if c := x.CreatedAt.Compare(y.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
	page, err := paginate(items, func(m store.Model) string { return m.ID }, r.URL.Query(),
		func(m store.Model) any { return toModelDTO(m, slugs[m.ProviderID]) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (a *api) getModel(w http.ResponseWriter, r *http.Request) error {
	m, p, err := a.orgModel(r.Context(), a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toModelDTO(m, p.Slug))
	return nil
}

type modelCreateRequest struct {
	ProviderID      string          `json:"provider_id"`
	Name            string          `json:"name"`
	UpstreamID      string          `json:"upstream_id"`
	PricingOverride json.RawMessage `json:"pricing_override"`
	Capabilities    json.RawMessage `json:"capabilities"`
	Enabled         *bool           `json:"enabled"`
}

func (a *api) createModel(w http.ResponseWriter, r *http.Request) error {
	var req modelCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if !validName(req.Name, maxModelNameLen) {
		return badRequest("name must be 1-200 characters without whitespace or control characters")
	}
	upstream := req.UpstreamID
	if upstream == "" {
		// The data plane sends UpstreamID upstream verbatim: never leave it empty.
		upstream = req.Name
	}
	if !validName(upstream, maxModelNameLen) {
		return badRequest("upstream_id must be 1-200 characters without whitespace or control characters")
	}
	pricing, err := checkPricing(req.PricingOverride)
	if err != nil {
		return err
	}
	caps, err := checkCapabilities(req.Capabilities)
	if err != nil {
		return err
	}
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, req.ProviderID)
	if err != nil {
		if asAPIError(err).Code == codeNotFound {
			return invalidReference("provider_id does not refer to an existing provider")
		}
		return err
	}
	m, err := a.st.CreateModel(ctx, store.Model{ProviderID: p.ID, Name: req.Name, UpstreamID: upstream,
		PricingOverride: pricing, Capabilities: caps, Enabled: req.Enabled == nil || *req.Enabled})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toModelDTO(m, p.Slug))
	return nil
}

type modelPatchRequest struct {
	// ProviderID is accepted only to be refused with a clear message.
	ProviderID      *string         `json:"provider_id"`
	Name            *string         `json:"name"`
	UpstreamID      *string         `json:"upstream_id"`
	PricingOverride json.RawMessage `json:"pricing_override"`
	Capabilities    json.RawMessage `json:"capabilities"`
	Enabled         *bool           `json:"enabled"`
}

func (a *api) updateModel(w http.ResponseWriter, r *http.Request) error {
	var req modelPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.ProviderID != nil {
		return badRequest("provider_id is immutable")
	}
	ctx := r.Context()
	var out store.Model
	var prov store.Provider
	err := a.st.InTx(ctx, func(tx store.Store) error {
		cur, p, err := a.orgModel(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		prov = p
		if req.Name != nil {
			if !validName(*req.Name, maxModelNameLen) {
				return badRequest("name must be 1-200 characters without whitespace or control characters")
			}
			cur.Name = *req.Name
		}
		if req.UpstreamID != nil {
			if !validName(*req.UpstreamID, maxModelNameLen) {
				return badRequest("upstream_id must be 1-200 characters without whitespace or control characters")
			}
			cur.UpstreamID = *req.UpstreamID
		}
		if req.PricingOverride != nil {
			if cur.PricingOverride, err = checkPricing(req.PricingOverride); err != nil {
				return err
			}
		}
		if req.Capabilities != nil {
			if cur.Capabilities, err = checkCapabilities(req.Capabilities); err != nil {
				return err
			}
		}
		if req.Enabled != nil {
			cur.Enabled = *req.Enabled
		}
		out, err = tx.UpdateModel(ctx, cur)
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toModelDTO(out, prov.Slug))
	return nil
}

func (a *api) deleteModel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	m, _, err := a.orgModel(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteModel(ctx, m.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// checkPricing validates pricing_override: a JSON object of at most 4 KiB whose
// keys are the three price fields (see pricing.ParseModelOverride). Absent
// means "{}". The message names the field and never echoes the value.
func checkPricing(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	if len(raw) > maxPricingBytes {
		return nil, badRequest("pricing_override must be a JSON object of at most 4 KiB")
	}
	if _, err := pricing.ParseModelOverride(raw); err != nil {
		return nil, badRequest(strings.TrimPrefix(err.Error(), pricing.ErrInvalid.Error()+": "))
	}
	return raw, nil
}

// checkCapabilities validates capabilities: an array of at most 32 non-empty
// strings. Absent means "[]".
func checkCapabilities(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return json.RawMessage("[]"), nil
	}
	var caps []string
	if json.Unmarshal(raw, &caps) != nil || caps == nil || len(caps) > maxCapabilities {
		return nil, badRequest("capabilities must be an array of at most 32 strings")
	}
	for _, c := range caps {
		if c == "" || len(c) > maxCapabilityLength {
			return nil, badRequest("capabilities must contain non-empty strings of at most 64 bytes")
		}
	}
	return raw, nil
}
