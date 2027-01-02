package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/zapway/zapway/internal/modelwatch"
	"github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/provider"
)

// NewModelLister returns the model watch's way to list a provider's models. It
// builds the adapter as the admin API does: stored credentials, the address
// guard and the identity-host check. It reads Store, Cipher, Providers, Guard
// and Logger of d. Its errors never repeat an upstream message.
func NewModelLister(d Deps) modelwatch.Lister {
	a := newAPI(d)
	return func(ctx context.Context, row store.Provider) ([]provider.ModelInfo, error) {
		p, err := a.liveProvider(ctx, row)
		if err != nil {
			var ae apiError
			if errors.As(err, &ae) {
				return nil, errors.New(ae.Message)
			}
			return nil, errors.New("the provider could not be set up")
		}
		found, err := p.ListModels(ctx)
		if err != nil && !errors.Is(err, provider.ErrNotSupported) {
			// An upstream message can echo key material.
			return nil, errors.New(probeMessage(err))
		}
		return found, err
	}
}

type modelReplacementDTO struct {
	UpstreamID string `json:"upstream_id"`
	// Source is "public_feed" or "similar_name".
	Source string `json:"source"`
	// Prices are USD per 1M tokens; null when unknown.
	InputPerMtok  *float64 `json:"input_per_mtok"`
	OutputPerMtok *float64 `json:"output_per_mtok"`
}

type modelProblemDTO struct {
	Kind         string     `json:"kind"`
	Models       []string   `json:"models"`
	UpstreamID   string     `json:"upstream_id"`
	Region       string     `json:"region"`
	ShutdownDate *time.Time `json:"shutdown_date"`
	// DateSource is "provider", "public_feed" or "".
	DateSource  string               `json:"date_source"`
	CheckedAt   *time.Time           `json:"checked_at"`
	Replacement *modelReplacementDTO `json:"replacement"`
}

type modelListStatusDTO struct {
	ProviderID string     `json:"provider_id"`
	Provider   string     `json:"provider"`
	Supported  bool       `json:"supported"`
	FetchedAt  *time.Time `json:"fetched_at"`
	Error      string     `json:"error"`
}

type modelFeedDTO struct {
	Enabled   bool       `json:"enabled"`
	FetchedAt *time.Time `json:"fetched_at"`
	Error     string     `json:"error"`
}

type modelWatchDTO struct {
	// Enabled is false when this deployment runs no model watch.
	Enabled   bool                 `json:"enabled"`
	Feed      modelFeedDTO         `json:"feed"`
	Problems  []modelProblemDTO    `json:"problems"`
	Providers []modelListStatusDTO `json:"providers"`
}

func (a *api) modelWatchView(ctx context.Context) (modelWatchDTO, error) {
	out := modelWatchDTO{Enabled: a.modelWatch && a.settings.On(ctx, settings.ModelWatch), Problems: []modelProblemDTO{}, Providers: []modelListStatusDTO{}}
	report, err := modelwatch.Build(ctx, modelwatch.Deps{Store: a.st, Pricing: a.pricing, Now: a.now},
		principalFrom(ctx).User.OrgID)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	usd := func(n *int64) *float64 {
		if n == nil {
			return nil
		}
		v := float64(*n) / 1e9
		return &v
	}
	for _, p := range report.Problems {
		d := modelProblemDTO{Kind: p.Kind, Models: p.Models, UpstreamID: p.UpstreamID, Region: p.Region,
			ShutdownDate: timeOrNil(p.ShutdownAt), DateSource: p.DateSource, CheckedAt: timeOrNil(p.CheckedAt)}
		if r := p.Replacement; r != nil {
			d.Replacement = &modelReplacementDTO{UpstreamID: r.UpstreamID, Source: r.Source,
				InputPerMtok: usd(r.InputNano), OutputPerMtok: usd(r.OutputNano)}
		}
		out.Problems = append(out.Problems, d)
	}
	for _, p := range report.Providers {
		out.Providers = append(out.Providers, modelListStatusDTO{ProviderID: p.ID, Provider: p.Slug, Supported: p.Supported,
			FetchedAt: timeOrNil(p.FetchedAt), Error: p.Error})
	}
	allowed, err := a.st.GetSetting(ctx, modelwatch.SettingPublicFeed)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return out, mapStoreError(opRead, err)
	}
	out.Feed.Enabled = allowed == "on"
	listings, err := a.st.ListModelListings(ctx)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	for _, l := range listings {
		if l.Source == "feed" {
			out.Feed.FetchedAt, out.Feed.Error = timeOrNil(l.FetchedAt), l.Error
		}
	}
	return out, nil
}

// getModelWatch lists the model problems and how current the lists are.
func (a *api) getModelWatch(w http.ResponseWriter, r *http.Request) error {
	out, err := a.modelWatchView(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// putModelFeed allows or stops the public retirement feed, for the whole gateway.
func (a *api) putModelFeed(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Enabled == nil {
		return badRequest("enabled is required")
	}
	value := "off"
	if *req.Enabled {
		value = "on"
	}
	if err := a.st.SetSetting(r.Context(), modelwatch.SettingPublicFeed, value); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.getModelWatch(w, r)
}
