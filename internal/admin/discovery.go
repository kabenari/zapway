package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

const maxImport = 500

type upstreamModelDTO struct {
	ID              string   `json:"id"`
	DisplayName     string   `json:"display_name"`
	ContextWindow   int      `json:"context_window"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	Capabilities    []string `json:"capabilities"`
	Imported        bool     `json:"imported"`
}

type upstreamModelsDTO struct {
	// Supported is false for types without model discovery.
	Supported bool               `json:"supported"`
	Data      []upstreamModelDTO `json:"data"`
}

// listUpstreamModels asks the provider which models it serves.
func (a *api) listUpstreamModels(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	row, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	p, err := a.liveProvider(ctx, row)
	if err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	found, err := p.ListModels(pctx)
	if errors.Is(err, provider.ErrNotSupported) {
		writeJSON(w, http.StatusOK, upstreamModelsDTO{Data: []upstreamModelDTO{}})
		return nil
	}
	if err != nil {
		// Err stays nil: an upstream message can echo key material.
		return apiError{Status: http.StatusBadGateway, Code: codeProviderRequestFailed, Message: probeMessage(err)}
	}
	existing, err := a.st.ListModels(ctx, row.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	have := make(map[string]bool, len(existing))
	for _, m := range existing {
		have[m.UpstreamID] = true
	}
	out := upstreamModelsDTO{Supported: true, Data: make([]upstreamModelDTO, 0, len(found))}
	for _, m := range found {
		caps := make([]string, 0, len(m.Capabilities))
		for _, c := range m.Capabilities {
			caps = append(caps, string(c))
		}
		out.Data = append(out.Data, upstreamModelDTO{ID: m.ID, DisplayName: m.DisplayName, ContextWindow: m.ContextWindow,
			MaxOutputTokens: m.MaxOutputTokens, Capabilities: caps, Imported: have[m.ID]})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type importModel struct {
	UpstreamID   string          `json:"upstream_id"`
	Name         string          `json:"name"`
	Capabilities json.RawMessage `json:"capabilities"`
}

type importRequest struct {
	Models []importModel `json:"models"`
}

type importResultDTO struct {
	Created []modelDTO `json:"created"`
	// Skipped are names this provider already has.
	Skipped []string `json:"skipped"`
}

// importModels creates many models at once, in one transaction. Names that
// already exist are skipped, so importing twice is harmless.
func (a *api) importModels(w http.ResponseWriter, r *http.Request) error {
	var req importRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if len(req.Models) == 0 || len(req.Models) > maxImport {
		return badRequest("models must hold 1 to 500 entries")
	}
	rows := make([]store.Model, 0, len(req.Models))
	for _, m := range req.Models {
		name := m.Name
		if name == "" {
			name = m.UpstreamID
		}
		if !validName(name, maxModelNameLen) || !validName(m.UpstreamID, maxModelNameLen) {
			return badRequest("name and upstream_id must be 1-200 characters without whitespace or control characters")
		}
		caps, err := checkCapabilities(m.Capabilities)
		if err != nil {
			return err
		}
		rows = append(rows, store.Model{Name: name, UpstreamID: m.UpstreamID, Capabilities: caps,
			PricingOverride: json.RawMessage("{}"), Enabled: true})
	}
	ctx := r.Context()
	out := importResultDTO{}
	err := a.st.InTx(ctx, func(tx store.Store) error {
		out = importResultDTO{Created: []modelDTO{}, Skipped: []string{}}
		p, err := a.orgProvider(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		existing, err := tx.ListModels(ctx, p.ID)
		if err != nil {
			return mapStoreError(opRead, err)
		}
		names := make([]string, 0, len(existing))
		for _, m := range existing {
			names = append(names, m.Name)
		}
		for _, row := range rows {
			if slices.Contains(names, row.Name) {
				out.Skipped = append(out.Skipped, row.Name)
				continue
			}
			row.ProviderID = p.ID
			m, err := tx.CreateModel(ctx, row)
			if err != nil {
				return mapStoreError(opWrite, err)
			}
			names = append(names, m.Name)
			out.Created = append(out.Created, toModelDTO(m, p.Slug))
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
