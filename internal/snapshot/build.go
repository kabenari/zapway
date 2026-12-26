package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// Reader is the subset of store.Store the builder reads. store.Store satisfies
// it. It deliberately has no user methods, so password hashes can never reach
// the snapshot.
type Reader interface {
	ListOrgs(ctx context.Context) ([]store.Org, error)
	ListTeams(ctx context.Context, orgID string) ([]store.Team, error)
	ListVirtualKeys(ctx context.Context, orgID string) ([]store.VirtualKey, error)
	ListProviders(ctx context.Context, orgID string) ([]store.Provider, error)
	ListAllCredentials(ctx context.Context) ([]store.ProviderCredential, error)
	ListAllModels(ctx context.Context) ([]store.Model, error)
	ListAliases(ctx context.Context, orgID string) ([]store.Alias, error)
	ListConfigs(ctx context.Context, orgID string) ([]store.Config, error)
	ListPolicies(ctx context.Context) ([]store.Policy, error)
	ListBudgets(ctx context.Context) ([]store.Budget, error)
}

// Source is a Reader that can also say when the store changed.
type Source interface {
	Reader
	Changes(ctx context.Context) <-chan struct{}
}

// Decrypter opens stored credential ciphertexts. *secrets.Cipher satisfies it.
//
// A nil Decrypter means "no master key": Build then fails only if enabled
// credentials exist. Pass an untyped nil, never a nil *secrets.Cipher, which
// would make the interface non-nil.
type Decrypter interface {
	Decrypt(ciphertext string, aad []byte) (secrets.Secret, error)
}

// list runs one store read, checking for cancellation first.
func list[T any](ctx context.Context, what string, fn func(context.Context) ([]T, error)) ([]T, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("snapshot: build: %w", err)
	}
	rows, err := fn(ctx)
	if err != nil {
		return nil, fmt.Errorf("snapshot: build: list %s: %w", what, err)
	}
	return rows, nil
}

// Build reads the whole config store through r and returns a new Snapshot. It
// never mutates r. version and now are supplied by the caller so tests are
// deterministic.
//
// The store has no read-only transaction, so each read is its own statement.
// Children are read before their parents (policies, budgets, credentials and
// models before providers; keys and aliases before configs and teams). A row
// written mid-build therefore never points at a parent that is missing from the
// build, and Build records an Issue and drops the row if one does. Any such
// write also signals Store.Changes, so the next build heals the view.
func Build(ctx context.Context, r Reader, dec Decrypter, version uint64, now time.Time) (*Snapshot, error) {
	orgs, err := list(ctx, "orgs", r.ListOrgs)
	if err != nil {
		return nil, err
	}
	policies, err := list(ctx, "policies", r.ListPolicies)
	if err != nil {
		return nil, err
	}
	budgets, err := list(ctx, "budgets", r.ListBudgets)
	if err != nil {
		return nil, err
	}
	models, err := list(ctx, "models", r.ListAllModels)
	if err != nil {
		return nil, err
	}

	var keys []store.VirtualKey
	var aliases []store.Alias
	for _, o := range orgs {
		ks, err := list(ctx, "virtual keys", func(ctx context.Context) ([]store.VirtualKey, error) { return r.ListVirtualKeys(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		keys = append(keys, ks...)
		as, err := list(ctx, "aliases", func(ctx context.Context) ([]store.Alias, error) { return r.ListAliases(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		aliases = append(aliases, as...)
	}

	var providers []store.Provider
	var configs []store.Config
	var teams []store.Team
	for _, o := range orgs {
		ps, err := list(ctx, "providers", func(ctx context.Context) ([]store.Provider, error) { return r.ListProviders(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		providers = append(providers, ps...)
		cs, err := list(ctx, "configs", func(ctx context.Context) ([]store.Config, error) { return r.ListConfigs(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		configs = append(configs, cs...)
		ts, err := list(ctx, "teams", func(ctx context.Context) ([]store.Team, error) { return r.ListTeams(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		teams = append(teams, ts...)
	}

	// Credentials are read after providers. A provider's destination and its
	// secrets are changed in one transaction, and in this order a change landing
	// mid-build can never pair a new address with an old secret.
	creds, err := list(ctx, "credentials", r.ListAllCredentials)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{
		version:   version,
		builtAt:   now,
		keys:      make(map[string]*Key, len(keys)),
		keysByID:  make(map[string]*Key, len(keys)),
		orgs:      make(map[string]*Org, len(orgs)),
		teams:     make(map[string]*Team, len(teams)),
		provByID:  make(map[string]*Provider),
		provBySlg: make(map[orgSlug]*Provider),
		models:    make(map[modelKey]*Model, len(models)),
		aliases:   make(map[orgSlug]*Alias, len(aliases)),
		configs:   make(map[string]*Config, len(configs)),
		policies:  make(map[scopeKey]*Policy, len(policies)),
		budgets:   make(map[scopeKey][]Budget),
	}

	for _, o := range orgs {
		s.orgs[o.ID] = &Org{ID: o.ID, Slug: o.Slug, Name: o.Name}
	}
	for _, t := range teams {
		s.teams[t.ID] = &Team{ID: t.ID, OrgID: t.OrgID, Slug: t.Slug, Name: t.Name}
	}
	for _, c := range configs {
		s.configs[c.ID] = &Config{ID: c.ID, OrgID: c.OrgID, Name: c.Name, Body: c.Body, Version: c.Version}
	}
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		sp := &Provider{ID: p.ID, OrgID: p.OrgID, Slug: p.Slug, Type: p.Type, Name: p.Name, BaseURL: p.BaseURL, Settings: p.Settings}
		s.provByID[p.ID] = sp
		s.provBySlg[orgSlug{p.OrgID, p.Slug}] = sp
	}

	if err := s.attachCredentials(creds, dec); err != nil {
		return nil, err
	}

	for _, m := range models {
		if !m.Enabled {
			continue
		}
		if _, ok := s.provByID[m.ProviderID]; !ok {
			continue
		}
		sm := &Model{
			ID: m.ID, ProviderID: m.ProviderID, Name: m.Name, UpstreamID: m.UpstreamID,
			PricingOverride: m.PricingOverride, Capabilities: m.Capabilities, CreatedAt: m.CreatedAt,
		}
		if len(bytes.TrimSpace(m.PricingOverride)) > 0 {
			r, err := pricing.ParseModelOverride(m.PricingOverride)
			if err != nil {
				// A category only: the stored text is never echoed.
				s.issues = append(s.issues, Issue{Kind: IssueInvalidPricingOverride, Resource: "model", ID: m.ID, Detail: "pricing_override is not a valid price object"})
			} else {
				sm.Pricing = r
			}
		}
		s.models[modelKey{m.ProviderID, m.Name}] = sm
	}

	keyIDs := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		sk := &Key{
			ID: k.ID, OrgID: k.OrgID, Name: k.Name, Prefix: k.KeyPrefix,
			Metadata: k.Metadata, Disabled: k.Disabled, ExpiresAt: k.ExpiresAt,
		}
		if k.UserID != nil {
			sk.UserID = *k.UserID
		}
		if k.TeamID != nil {
			sk.TeamID = *k.TeamID
		}
		if k.ConfigID != nil {
			sk.ConfigID = *k.ConfigID
			if _, ok := s.configs[sk.ConfigID]; !ok {
				s.issues = append(s.issues, Issue{Kind: IssueDanglingKeyConfig, Resource: "virtual_key", ID: k.ID, Detail: "config " + sk.ConfigID + " not found"})
			}
		}
		s.keys[k.KeyHash] = sk
		s.keysByID[k.ID] = sk
		keyIDs[k.ID] = struct{}{}
	}

	for _, a := range aliases {
		if _, ok := s.configs[a.ConfigID]; !ok {
			s.issues = append(s.issues, Issue{Kind: IssueDanglingAliasConfig, Resource: "alias", ID: a.ID, Detail: "config " + a.ConfigID + " not found; alias dropped"})
			continue
		}
		s.aliases[orgSlug{a.OrgID, a.Name}] = &Alias{ID: a.ID, OrgID: a.OrgID, Name: a.Name, ConfigID: a.ConfigID, CreatedAt: a.CreatedAt}
	}

	scopeExists := func(scope store.ScopeType, id string) bool {
		switch scope {
		case store.ScopeOrg:
			_, ok := s.orgs[id]
			return ok
		case store.ScopeTeam:
			_, ok := s.teams[id]
			return ok
		case store.ScopeKey:
			_, ok := keyIDs[id]
			return ok
		}
		return false
	}
	for _, p := range policies {
		if !scopeExists(p.ScopeType, p.ScopeID) {
			s.issues = append(s.issues, Issue{Kind: IssueOrphanPolicy, Resource: "policy", ID: p.ID, Detail: fmt.Sprintf("%s scope %s not found; policy dropped", p.ScopeType, p.ScopeID)})
			continue
		}
		s.policies[scopeKey{p.ScopeType, p.ScopeID}] = &Policy{ScopeType: p.ScopeType, ScopeID: p.ScopeID, Body: p.Body}
	}
	for _, b := range budgets {
		if !scopeExists(b.ScopeType, b.ScopeID) {
			s.issues = append(s.issues, Issue{Kind: IssueOrphanBudget, Resource: "budget", ID: b.ID, Detail: fmt.Sprintf("%s scope %s not found; budget dropped", b.ScopeType, b.ScopeID)})
			continue
		}
		k := scopeKey{b.ScopeType, b.ScopeID}
		s.budgets[k] = append(s.budgets[k], Budget{
			ScopeType: b.ScopeType, ScopeID: b.ScopeID, Period: b.Period,
			LimitNanoUSD: b.LimitNanoUSD, SpentNanoUSD: b.SpentNanoUSD, ResetAt: b.ResetAt,
		})
		s.stats.Budgets++
	}

	s.buildListing()

	s.stats.Orgs = len(s.orgs)
	s.stats.Teams = len(s.teams)
	s.stats.Keys = len(s.keys)
	s.stats.Providers = len(s.provByID)
	s.stats.Models = len(s.models)
	s.stats.Aliases = len(s.aliases)
	s.stats.Configs = len(s.configs)
	s.stats.Policies = len(s.policies)
	return s, nil
}

// attachCredentials decrypts the enabled credentials of enabled providers and
// attaches them to their providers. Disabled credentials are never decrypted.
func (s *Snapshot) attachCredentials(creds []store.ProviderCredential, dec Decrypter) error {
	var want []store.ProviderCredential
	for _, c := range creds {
		if !c.Enabled {
			continue
		}
		if _, ok := s.provByID[c.ProviderID]; !ok {
			continue
		}
		want = append(want, c)
	}
	if len(want) > 0 && dec == nil {
		return fmt.Errorf("snapshot: build: %d enabled provider credentials are stored but no master key is configured: %w", len(want), secrets.ErrMasterKeyMissing)
	}
	for _, c := range want {
		secret, err := dec.Decrypt(c.Ciphertext, secrets.CredentialAAD(c.ID))
		if err != nil {
			// Detail is a category, never the decrypt error text.
			s.issues = append(s.issues, Issue{Kind: IssueCredentialUndecryptable, Resource: "provider_credential", ID: c.ID, Detail: decryptCategory(err) + "; credential dropped"})
			continue
		}
		p := s.provByID[c.ProviderID]
		p.Credentials = append(p.Credentials, Credential{ID: c.ID, Label: c.Label, Secret: secret, Weight: c.Weight})
		s.stats.Credentials++
	}
	return nil
}

func decryptCategory(err error) string {
	switch {
	case errors.Is(err, secrets.ErrUnknownKeyVersion):
		return "key version not available"
	case errors.Is(err, secrets.ErrInvalidCiphertext):
		return "malformed ciphertext"
	default:
		return "wrong key or corrupt ciphertext"
	}
}
