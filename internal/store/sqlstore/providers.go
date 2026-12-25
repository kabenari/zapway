package sqlstore

import (
	"context"
	"fmt"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

func validateProvider(p store.Provider) (settings string, err error) {
	if err := store.ValidateSlug(p.Slug); err != nil {
		return "", err
	}
	if err := required("provider type", p.Type); err != nil {
		return "", err
	}
	return jsonText("provider settings", p.Settings)
}

// CreateProvider implements store.Providers.
func (s *Store) CreateProvider(ctx context.Context, p store.Provider) (store.Provider, error) {
	settings, err := validateProvider(p)
	if err != nil {
		return store.Provider{}, fmt.Errorf("create provider: %w", err)
	}
	now := s.now()
	var row sqlcgen.Provider
	err = s.write(ctx, "create provider", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateProvider(ctx, sqlcgen.CreateProviderParams{
			ID: idOr(p.ID, store.PrefixProvider), OrgID: p.OrgID, Slug: p.Slug, Type: p.Type, Name: p.Name,
			BaseUrl: p.BaseURL, Settings: settings, Enabled: p.Enabled,
			CreatedAt: tsOr(p.CreatedAt, now), UpdatedAt: tsOr(p.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.Provider{}, err
	}
	return providerFrom(row), nil
}

// GetProvider implements store.Providers.
func (s *Store) GetProvider(ctx context.Context, id string) (store.Provider, error) {
	row, err := s.r.GetProvider(ctx, id)
	return one(s.d, "get provider", row, err, providerFrom)
}

// GetProviderBySlug implements store.Providers.
func (s *Store) GetProviderBySlug(ctx context.Context, orgID, slug string) (store.Provider, error) {
	row, err := s.r.GetProviderBySlug(ctx, sqlcgen.GetProviderBySlugParams{OrgID: orgID, Slug: slug})
	return one(s.d, "get provider by slug", row, err, providerFrom)
}

// ListProviders implements store.Providers.
func (s *Store) ListProviders(ctx context.Context, orgID string) ([]store.Provider, error) {
	rows, err := s.r.ListProviders(ctx, orgID)
	return many(s.d, "list providers", rows, err, providerFrom)
}

// UpdateProvider implements store.Providers.
func (s *Store) UpdateProvider(ctx context.Context, p store.Provider) (store.Provider, error) {
	settings, err := validateProvider(p)
	if err != nil {
		return store.Provider{}, fmt.Errorf("update provider: %w", err)
	}
	var row sqlcgen.Provider
	err = s.write(ctx, "update provider", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateProvider(ctx, sqlcgen.UpdateProviderParams{
			Slug: p.Slug, Type: p.Type, Name: p.Name, BaseUrl: p.BaseURL, Settings: settings,
			Enabled: p.Enabled, UpdatedAt: s.now().UnixMilli(), ID: p.ID,
		})
		return err
	})
	if err != nil {
		return store.Provider{}, err
	}
	return providerFrom(row), nil
}

// DeleteProvider implements store.Providers. Credentials and models cascade
// through their foreign keys.
func (s *Store) DeleteProvider(ctx context.Context, id string) error {
	return s.del(ctx, "delete provider", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteProvider(ctx, id) })
}

// CreateCredential implements store.Credentials. A zero KeyVersion or Weight
// defaults to 1.
func (s *Store) CreateCredential(ctx context.Context, c store.ProviderCredential) (store.ProviderCredential, error) {
	if err := required("credential ciphertext", c.Ciphertext); err != nil {
		return store.ProviderCredential{}, fmt.Errorf("create credential: %w", err)
	}
	now := s.now()
	var row sqlcgen.ProviderCredential
	err := s.write(ctx, "create credential", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateCredential(ctx, sqlcgen.CreateCredentialParams{
			ID: idOr(c.ID, store.PrefixCredential), ProviderID: c.ProviderID, Label: c.Label, Ciphertext: c.Ciphertext,
			KeyVersion: int64(intOr(c.KeyVersion, 1)), Weight: int64(intOr(c.Weight, 1)), Enabled: c.Enabled,
			CreatedAt: tsOr(c.CreatedAt, now), UpdatedAt: tsOr(c.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.ProviderCredential{}, err
	}
	return credentialFrom(row), nil
}

// GetCredential implements store.Credentials.
func (s *Store) GetCredential(ctx context.Context, id string) (store.ProviderCredential, error) {
	row, err := s.r.GetCredential(ctx, id)
	return one(s.d, "get credential", row, err, credentialFrom)
}

// ListCredentials implements store.Credentials.
func (s *Store) ListCredentials(ctx context.Context, providerID string) ([]store.ProviderCredential, error) {
	rows, err := s.r.ListCredentials(ctx, providerID)
	return many(s.d, "list credentials", rows, err, credentialFrom)
}

// ListAllCredentials implements store.Credentials.
func (s *Store) ListAllCredentials(ctx context.Context) ([]store.ProviderCredential, error) {
	rows, err := s.r.ListAllCredentials(ctx)
	return many(s.d, "list all credentials", rows, err, credentialFrom)
}

// UpdateCredential implements store.Credentials.
func (s *Store) UpdateCredential(ctx context.Context, c store.ProviderCredential) (store.ProviderCredential, error) {
	if err := required("credential ciphertext", c.Ciphertext); err != nil {
		return store.ProviderCredential{}, fmt.Errorf("update credential: %w", err)
	}
	var row sqlcgen.ProviderCredential
	err := s.write(ctx, "update credential", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateCredential(ctx, sqlcgen.UpdateCredentialParams{
			Label: c.Label, Ciphertext: c.Ciphertext, KeyVersion: int64(intOr(c.KeyVersion, 1)),
			Weight: int64(intOr(c.Weight, 1)), Enabled: c.Enabled, UpdatedAt: s.now().UnixMilli(), ID: c.ID,
		})
		return err
	})
	if err != nil {
		return store.ProviderCredential{}, err
	}
	return credentialFrom(row), nil
}

// DeleteCredential implements store.Credentials.
func (s *Store) DeleteCredential(ctx context.Context, id string) error {
	return s.del(ctx, "delete credential", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteCredential(ctx, id) })
}

func validateModel(m store.Model) (pricing, caps string, err error) {
	// The name may contain "/" (for example "meta-llama/Llama-3.1-8B"), so it
	// is not validated as a slug.
	if err := required("model name", m.Name); err != nil {
		return "", "", err
	}
	if pricing, err = jsonText("model pricing_override", m.PricingOverride); err != nil {
		return "", "", err
	}
	if caps, err = jsonText("model capabilities", m.Capabilities); err != nil {
		return "", "", err
	}
	return pricing, caps, nil
}

// CreateModel implements store.Models.
func (s *Store) CreateModel(ctx context.Context, m store.Model) (store.Model, error) {
	pricing, caps, err := validateModel(m)
	if err != nil {
		return store.Model{}, fmt.Errorf("create model: %w", err)
	}
	now := s.now()
	var row sqlcgen.Model
	err = s.write(ctx, "create model", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateModel(ctx, sqlcgen.CreateModelParams{
			ID: idOr(m.ID, store.PrefixModel), ProviderID: m.ProviderID, Name: m.Name, UpstreamID: m.UpstreamID,
			PricingOverride: pricing, Capabilities: caps, Enabled: m.Enabled,
			CreatedAt: tsOr(m.CreatedAt, now), UpdatedAt: tsOr(m.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.Model{}, err
	}
	return modelFrom(row), nil
}

// GetModel implements store.Models.
func (s *Store) GetModel(ctx context.Context, id string) (store.Model, error) {
	row, err := s.r.GetModel(ctx, id)
	return one(s.d, "get model", row, err, modelFrom)
}

// ListModels implements store.Models.
func (s *Store) ListModels(ctx context.Context, providerID string) ([]store.Model, error) {
	rows, err := s.r.ListModels(ctx, providerID)
	return many(s.d, "list models", rows, err, modelFrom)
}

// ListAllModels implements store.Models.
func (s *Store) ListAllModels(ctx context.Context) ([]store.Model, error) {
	rows, err := s.r.ListAllModels(ctx)
	return many(s.d, "list all models", rows, err, modelFrom)
}

// UpdateModel implements store.Models.
func (s *Store) UpdateModel(ctx context.Context, m store.Model) (store.Model, error) {
	pricing, caps, err := validateModel(m)
	if err != nil {
		return store.Model{}, fmt.Errorf("update model: %w", err)
	}
	var row sqlcgen.Model
	err = s.write(ctx, "update model", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateModel(ctx, sqlcgen.UpdateModelParams{
			Name: m.Name, UpstreamID: m.UpstreamID, PricingOverride: pricing, Capabilities: caps,
			Enabled: m.Enabled, UpdatedAt: s.now().UnixMilli(), ID: m.ID,
		})
		return err
	})
	if err != nil {
		return store.Model{}, err
	}
	return modelFrom(row), nil
}

// DeleteModel implements store.Models.
func (s *Store) DeleteModel(ctx context.Context, id string) error {
	return s.del(ctx, "delete model", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteModel(ctx, id) })
}

// CreateConfig implements store.Configs. The first version is 1.
func (s *Store) CreateConfig(ctx context.Context, c store.Config) (store.Config, error) {
	if err := required("config name", c.Name); err != nil {
		return store.Config{}, fmt.Errorf("create config: %w", err)
	}
	body, err := jsonText("config body", c.Body)
	if err != nil {
		return store.Config{}, fmt.Errorf("create config: %w", err)
	}
	now := s.now()
	var row sqlcgen.Config
	err = s.write(ctx, "create config", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateConfig(ctx, sqlcgen.CreateConfigParams{
			ID: idOr(c.ID, store.PrefixConfig), OrgID: c.OrgID, Name: c.Name, Body: body,
			CreatedAt: tsOr(c.CreatedAt, now), UpdatedAt: tsOr(c.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.Config{}, err
	}
	return configFrom(row), nil
}

// GetConfig implements store.Configs.
func (s *Store) GetConfig(ctx context.Context, id string) (store.Config, error) {
	row, err := s.r.GetConfig(ctx, id)
	return one(s.d, "get config", row, err, configFrom)
}

// ListConfigs implements store.Configs.
func (s *Store) ListConfigs(ctx context.Context, orgID string) ([]store.Config, error) {
	rows, err := s.r.ListConfigs(ctx, orgID)
	return many(s.d, "list configs", rows, err, configFrom)
}

// UpdateConfig implements store.Configs and bumps the version.
func (s *Store) UpdateConfig(ctx context.Context, c store.Config) (store.Config, error) {
	if err := required("config name", c.Name); err != nil {
		return store.Config{}, fmt.Errorf("update config: %w", err)
	}
	body, err := jsonText("config body", c.Body)
	if err != nil {
		return store.Config{}, fmt.Errorf("update config: %w", err)
	}
	var row sqlcgen.Config
	err = s.write(ctx, "update config", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateConfig(ctx, sqlcgen.UpdateConfigParams{Name: c.Name, Body: body, UpdatedAt: s.now().UnixMilli(), ID: c.ID})
		return err
	})
	if err != nil {
		return store.Config{}, err
	}
	return configFrom(row), nil
}

// DeleteConfig implements store.Configs. A config still used by an alias or a
// virtual key fails with store.ErrReference.
func (s *Store) DeleteConfig(ctx context.Context, id string) error {
	return s.del(ctx, "delete config", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteConfig(ctx, id) })
}

// CreateAlias implements store.Aliases.
func (s *Store) CreateAlias(ctx context.Context, a store.Alias) (store.Alias, error) {
	if err := store.ValidateSlug(a.Name); err != nil {
		return store.Alias{}, fmt.Errorf("create alias: %w", err)
	}
	now := s.now()
	var row sqlcgen.Alias
	err := s.write(ctx, "create alias", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.CreateAlias(ctx, sqlcgen.CreateAliasParams{
			ID: idOr(a.ID, store.PrefixAlias), OrgID: a.OrgID, Name: a.Name, ConfigID: a.ConfigID,
			CreatedAt: tsOr(a.CreatedAt, now), UpdatedAt: tsOr(a.UpdatedAt, now),
		})
		return err
	})
	if err != nil {
		return store.Alias{}, err
	}
	return aliasFrom(row), nil
}

// GetAlias implements store.Aliases.
func (s *Store) GetAlias(ctx context.Context, id string) (store.Alias, error) {
	row, err := s.r.GetAlias(ctx, id)
	return one(s.d, "get alias", row, err, aliasFrom)
}

// ListAliases implements store.Aliases.
func (s *Store) ListAliases(ctx context.Context, orgID string) ([]store.Alias, error) {
	rows, err := s.r.ListAliases(ctx, orgID)
	return many(s.d, "list aliases", rows, err, aliasFrom)
}

// UpdateAlias implements store.Aliases.
func (s *Store) UpdateAlias(ctx context.Context, a store.Alias) (store.Alias, error) {
	if err := store.ValidateSlug(a.Name); err != nil {
		return store.Alias{}, fmt.Errorf("update alias: %w", err)
	}
	var row sqlcgen.Alias
	err := s.write(ctx, "update alias", true, func(q *sqlcgen.Queries) (err error) {
		row, err = q.UpdateAlias(ctx, sqlcgen.UpdateAliasParams{Name: a.Name, ConfigID: a.ConfigID, UpdatedAt: s.now().UnixMilli(), ID: a.ID})
		return err
	})
	if err != nil {
		return store.Alias{}, err
	}
	return aliasFrom(row), nil
}

// DeleteAlias implements store.Aliases.
func (s *Store) DeleteAlias(ctx context.Context, id string) error {
	return s.del(ctx, "delete alias", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteAlias(ctx, id) })
}
