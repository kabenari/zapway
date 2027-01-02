package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/clientaddr"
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
	ListServiceAccounts(ctx context.Context, orgID string) ([]store.ServiceAccount, error)
	ListProviders(ctx context.Context, orgID string) ([]store.Provider, error)
	ListAllCredentials(ctx context.Context) ([]store.ProviderCredential, error)
	ListProviderLimits(ctx context.Context) ([]store.ProviderLimit, error)
	ListAllModels(ctx context.Context) ([]store.Model, error)
	ListAliases(ctx context.Context, orgID string) ([]store.Alias, error)
	ListConfigs(ctx context.Context, orgID string) ([]store.Config, error)
	ListPolicies(ctx context.Context) ([]store.Policy, error)
	ListBudgets(ctx context.Context) ([]store.Budget, error)
	ListSharedBudgets(ctx context.Context, orgID string) ([]store.SharedBudget, error)
	ListSharedBudgetAttachments(ctx context.Context) ([]store.SharedBudgetAttachment, error)
	ListMCPServers(ctx context.Context) ([]store.MCPServer, error)
	ListMCPGrants(ctx context.Context) ([]store.MCPGrant, error)
	ListGuardrails(ctx context.Context) ([]store.Guardrail, error)
	ListGuardrailTargets(ctx context.Context) ([]store.GuardrailTarget, error)
	ListKeySources(ctx context.Context) (map[string][]string, error)
	TrafficBlocks(ctx context.Context) (store.TrafficBlocks, error)
	ListRequestTypeSettings(ctx context.Context) ([]store.RequestTypeSettings, error)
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
//
// Shared budget attachments are the exception, because a key without one would
// be served with no limit: see the reads around the keys below.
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
	// Attachments are read both before and after the keys, and merged. A key
	// created mid-build has them in the second read, one deleted mid-build in
	// the first, so a key is never held without its shared budgets.
	attached, err := list(ctx, "shared budget attachments", r.ListSharedBudgetAttachments)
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

	after, err := list(ctx, "shared budget attachments", r.ListSharedBudgetAttachments)
	if err != nil {
		return nil, err
	}
	for _, at := range after {
		if !slices.Contains(attached, at) {
			attached = append(attached, at)
		}
	}

	// A key created with its limits while this build ran can be read without
	// them, and would be refused until the next build. Read its rows again.
	late, lateBudgets, err := lateKeyLimits(ctx, r, keys, policies, budgets)
	if err != nil {
		return nil, err
	}
	policies, budgets = append(policies, late...), append(budgets, lateBudgets...)

	sources, err := r.ListKeySources(ctx)
	if err != nil {
		return nil, fmt.Errorf("snapshot: key sources: %w", err)
	}

	blocks, err := r.TrafficBlocks(ctx)
	if err != nil {
		return nil, fmt.Errorf("snapshot: traffic blocks: %w", err)
	}

	// Service accounts are read after keys, their children.
	accounts := map[string]store.ServiceAccount{}
	for _, o := range orgs {
		sas, err := list(ctx, "service accounts", func(ctx context.Context) ([]store.ServiceAccount, error) { return r.ListServiceAccounts(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		for _, sa := range sas {
			accounts[sa.ID] = sa
		}
	}

	// Shared budgets are read before providers, their parents.
	var shared []store.SharedBudget
	for _, o := range orgs {
		bs, err := list(ctx, "shared budgets", func(ctx context.Context) ([]store.SharedBudget, error) { return r.ListSharedBudgets(ctx, o.ID) })
		if err != nil {
			return nil, err
		}
		shared = append(shared, bs...)
	}
	lateShared, err := lateSharedLimits(ctx, r, attached, budgets)
	if err != nil {
		return nil, err
	}
	budgets = append(budgets, lateShared...)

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

	// Grants are read before the servers they name.
	grants, err := list(ctx, "mcp grants", r.ListMCPGrants)
	if err != nil {
		return nil, err
	}
	mcpServers, err := list(ctx, "mcp servers", r.ListMCPServers)
	if err != nil {
		return nil, err
	}

	// Targets are read before the guardrails they belong to.
	targets, err := list(ctx, "guardrail targets", r.ListGuardrailTargets)
	if err != nil {
		return nil, err
	}
	guardrails, err := list(ctx, "guardrails", r.ListGuardrails)
	if err != nil {
		return nil, err
	}

	requestTypes, err := list(ctx, "request type settings", r.ListRequestTypeSettings)
	if err != nil {
		return nil, err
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
		keyShared: make(map[string][]*SharedBudget),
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
	limits, err := list(ctx, "provider limits", r.ListProviderLimits)
	if err != nil {
		return nil, err
	}
	s.attachProviderLimits(limits)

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

	s.stopped, s.watchAddresses = blocks.Stopped, blocks.WatchAddresses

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
		if k.ServiceAccountID != nil {
			// The account is the key's identity for usage and logs. A missing
			// one disables the key.
			sa, ok := accounts[*k.ServiceAccountID]
			sk.ServiceAccountID, sk.UserID = *k.ServiceAccountID, *k.ServiceAccountID
			sk.Disabled = sk.Disabled || !ok || sa.Disabled
		}
		if k.PolicyID != nil {
			sk.PolicyID = *k.PolicyID
		}
		if k.ConfigID != nil {
			sk.ConfigID = *k.ConfigID
			if _, ok := s.configs[sk.ConfigID]; !ok {
				s.issues = append(s.issues, Issue{Kind: IssueDanglingKeyConfig, Resource: "virtual_key", ID: k.ID, Detail: "config " + sk.ConfigID + " not found"})
			}
		}
		if list := sources[k.ID]; len(list) > 0 {
			nets, err := clientaddr.ParsePrefixes(list)
			if err != nil || len(nets) == 0 {
				// A restriction that cannot be read must not become none.
				sk.Disabled = true
			}
			sk.AllowedSources = nets
		}
		sk.Paused = slices.Contains(blocks.Paused, k.ID)
		s.keys[k.KeyHash] = sk
		s.keysByID[k.ID] = sk
		keyIDs[k.ID] = struct{}{}
	}

	sharedByID := make(map[string]*SharedBudget, len(shared))
	for _, b := range shared {
		sb := &SharedBudget{ID: b.ID, OrgID: b.OrgID}
		if b.ProviderID != nil {
			sb.ProviderID = *b.ProviderID
		}
		sharedByID[b.ID] = sb
	}
	for _, at := range attached {
		k, kok := s.keysByID[at.KeyID]
		b, bok := sharedByID[at.BudgetID]
		// A row written mid-build heals on the next build.
		if kok && bok && k.OrgID == b.OrgID {
			s.keyShared[k.ID] = append(s.keyShared[k.ID], b)
		}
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
		case store.ScopeServiceAccount:
			_, ok := accounts[id]
			return ok
		case store.ScopeKey:
			_, ok := keyIDs[id]
			return ok
		case store.ScopeShared:
			_, ok := sharedByID[id]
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

	s.attachMCP(mcpServers, grants, dec)
	s.attachGuardrails(guardrails, targets, dec)
	s.attachRequestTypes(requestTypes)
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

// lateKeyLimits returns the key-scope policy and budget rows of the keys that
// had no policy in policies. It reads nothing when every key has one.
func lateKeyLimits(ctx context.Context, r Reader, keys []store.VirtualKey, policies []store.Policy, budgets []store.Budget) ([]store.Policy, []store.Budget, error) {
	missing := map[string]bool{}
	for _, k := range keys {
		missing[k.ID] = true
	}
	for _, p := range policies {
		if p.ScopeType == store.ScopeKey {
			delete(missing, p.ScopeID)
		}
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}
	ps, err := list(ctx, "policies", r.ListPolicies)
	if err != nil {
		return nil, nil, err
	}
	bs, err := list(ctx, "budgets", r.ListBudgets)
	if err != nil {
		return nil, nil, err
	}
	// Only a key that now has its policy gets the rows, so no budget is added
	// twice for a key that simply has no policy.
	found := map[string]bool{}
	ps = slices.DeleteFunc(ps, func(p store.Policy) bool {
		if p.ScopeType != store.ScopeKey || !missing[p.ScopeID] {
			return true
		}
		found[p.ScopeID] = true
		return false
	})
	bs = slices.DeleteFunc(bs, func(b store.Budget) bool {
		return b.ScopeType != store.ScopeKey || !found[b.ScopeID] ||
			slices.ContainsFunc(budgets, func(o store.Budget) bool { return o.ID == b.ID })
	})
	return ps, bs, nil
}

// lateSharedLimits returns the period rows of attached shared budgets that have
// none in budgets: ones created after budgets was read, which would otherwise
// limit nothing. It reads nothing when every attached budget has a row.
func lateSharedLimits(ctx context.Context, r Reader, attached []store.SharedBudgetAttachment, budgets []store.Budget) ([]store.Budget, error) {
	missing := map[string]bool{}
	for _, at := range attached {
		missing[at.BudgetID] = true
	}
	for _, b := range budgets {
		if b.ScopeType == store.ScopeShared {
			delete(missing, b.ScopeID)
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	bs, err := list(ctx, "budgets", r.ListBudgets)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(bs, func(b store.Budget) bool {
		return b.ScopeType != store.ScopeShared || !missing[b.ScopeID]
	}), nil
}

// attachProviderLimits puts each limit on its provider or credential. A row
// whose owner is disabled or gone limits nothing.
func (s *Snapshot) attachProviderLimits(rows []store.ProviderLimit) {
	for _, l := range rows {
		p, ok := s.provByID[l.ProviderID]
		if !ok {
			continue
		}
		lim := &Limit{RPM: l.RPM, TPM: l.TPM, BudgetNanoUSD: l.BudgetNanoUSD, Period: l.Period,
			BudgetEpoch: l.BudgetEpoch, SpentNanoUSD: l.SpentNanoUSD, ResetAt: l.ResetAt}
		if l.CredentialID == "" {
			p.Limit, p.Limited = lim, true
			continue
		}
		for i := range p.Credentials {
			if p.Credentials[i].ID == l.CredentialID {
				p.Credentials[i].Limit, p.Limited = lim, true
			}
		}
	}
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
