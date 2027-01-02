// Package snapshot holds the immutable in-memory view of the config store that
// the request path reads. It is the only configuration source on the hot path.
//
// A Manager builds a Snapshot from the store at startup and again after every
// change signal, then publishes it through a lock-free Holder. Request code
// calls Holder.Current once and reads from the returned Snapshot, so a slow or
// down database never stalls inference traffic.
//
// Everything reachable from a Snapshot is read-only. Accessors return pointers
// and slices into the snapshot to avoid per-request allocations; callers must
// not mutate them.
package snapshot

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// Key is a virtual key as the auth layer sees it. Disabled and expired keys
// stay in the snapshot: the auth layer owns that decision and its 401. Callers
// must not mutate it.
type Key struct {
	ID, OrgID, Name, Prefix  string
	UserID, TeamID, ConfigID string // "" = none
	// ServiceAccountID is set for a service account's key; UserID is then the
	// same id.
	ServiceAccountID string
	PolicyID         string // its limit policy; "" = none
	Metadata         json.RawMessage
	Disabled         bool
	ExpiresAt        time.Time // zero = never
	// AllowedSources are the prefixes the key may be used from; none allows
	// any address.
	AllowedSources []netip.Prefix
	// Paused means auto-protect paused the key until an admin resumes it.
	Paused bool
}

// Org is a tenant.
type Org struct{ ID, Slug, Name string }

// Team groups users inside an org.
type Team struct{ ID, OrgID, Slug, Name string }

// Provider is an enabled upstream provider with its decrypted credentials.
type Provider struct {
	ID, OrgID, Slug, Type, Name, BaseURL string
	Settings                             json.RawMessage
	// Credentials are the enabled, decryptable credentials ordered by
	// created_at, then id.
	Credentials []Credential
	// Limit caps every call to the provider; nil for none.
	Limit *Limit
	// Limited is true when the provider or any of its credentials has a
	// limit, so a request to any other provider does no limit work.
	Limited bool
}

// Limit is the configured limits of a provider or of one credential. A value
// of 0 is no limit. BudgetEpoch, SpentNanoUSD and ResetAt seed the live spend.
type Limit struct {
	RPM, TPM      int64
	BudgetNanoUSD int64
	Period        store.Period
	BudgetEpoch   int64
	SpentNanoUSD  int64
	ResetAt       time.Time
}

// Credential is one decrypted upstream credential.
type Credential struct {
	ID, Label string
	// Secret redacts itself in every formatter. Use Reveal to sign an upstream
	// call, and nowhere else.
	Secret secrets.Secret
	Weight int
	// Limit caps the calls made with this credential; nil for none.
	Limit *Limit
}

// Model is an enabled model of an enabled provider.
type Model struct {
	ID, ProviderID, Name, UpstreamID string
	PricingOverride, Capabilities    json.RawMessage
	// Pricing is PricingOverride parsed once at build time. The zero value
	// means the model has no per-model price; an unparsable override also
	// leaves it zero and records IssueInvalidPricingOverride.
	Pricing pricing.Rates
	// CreatedAt is the store row's creation time (zero if unknown).
	CreatedAt time.Time
}

// Alias is a stable model name that points at a config.
type Alias struct {
	ID, OrgID, Name, ConfigID string
	// CreatedAt is the store row's creation time (zero if unknown).
	CreatedAt time.Time
}

// ModelRef is one listable model: its slug and its model and provider rows.
type ModelRef struct {
	Slug     string // provider slug + "/" + model name
	Model    *Model
	Provider *Provider
}

// Config is a routing config. Body stays opaque here; WI-16 parses it.
type Config struct {
	ID, OrgID, Name string
	Body            json.RawMessage
	Version         int
}

// Policy is the access policy attached to one scope. Body stays opaque here;
// WI-14 parses and merges it.
type Policy struct {
	ScopeType store.ScopeType
	ScopeID   string
	Body      json.RawMessage
}

// Budget is a spend limit for one scope and period.
type Budget struct {
	ScopeType    store.ScopeType
	ScopeID      string
	Period       store.Period
	LimitNanoUSD int64
	// SpentNanoUSD is a seed value only. Live spend is WI-15 runtime state and
	// is not part of the snapshot.
	SpentNanoUSD int64
	ResetAt      time.Time
}

// SharedBudget is a named budget a key draws from. Its limits are
// Budgets(store.ScopeShared, ID).
type SharedBudget struct {
	ID, OrgID string
	// ProviderID limits it to calls that provider serves; "" counts every call.
	ProviderID string
}

// MCPServer is an enabled remote MCP server with its decrypted credential.
type MCPServer struct {
	ID, OrgID, Slug, Name, URL string
	// AuthHeader carries Secret to the server; both are empty for a server
	// that needs no credential.
	AuthHeader string
	Secret     secrets.Secret
}

// Stats counts what a snapshot holds.
type Stats struct {
	Orgs, Teams, Keys, Providers, Models, Credentials, Aliases, Configs, Policies, Budgets int
}

// IssueKind classifies a data problem found while building.
type IssueKind string

// Data problems recorded by Build. None of them fails a build.
const (
	// IssueOrphanPolicy means a policy's scope row is missing; the policy is dropped.
	IssueOrphanPolicy IssueKind = "orphan_policy"
	// IssueOrphanBudget means a budget's scope row is missing; the budget is dropped.
	IssueOrphanBudget IssueKind = "orphan_budget"
	// IssueDanglingKeyConfig means a key's config is missing; the key is kept.
	IssueDanglingKeyConfig IssueKind = "dangling_key_config"
	// IssueDanglingAliasConfig means an alias's config is missing; the alias is dropped.
	IssueDanglingAliasConfig IssueKind = "dangling_alias_config"
	// IssueInvalidPricingOverride means a model's pricing_override is not a valid
	// price object; the model is kept without a per-model price.
	IssueInvalidPricingOverride IssueKind = "invalid_pricing_override"
	// IssueCredentialUndecryptable means a credential could not be opened; it is dropped.
	IssueCredentialUndecryptable IssueKind = "credential_undecryptable" //nolint:gosec // G101 false positive: an issue-kind label, not a credential
)

// Issue is a data problem found at build time. It never carries secret
// material: Detail holds a category such as "wrong key or corrupt ciphertext",
// never an error string from a decrypt call.
type Issue struct {
	Kind     IssueKind
	Resource string
	ID       string
	Detail   string
}

type orgSlug struct{ org, slug string }
type modelKey struct{ providerID, name string }
type scopeKey struct {
	scope store.ScopeType
	id    string
}

// Snapshot is one immutable view of the config store. The zero value is not
// usable; obtain one from Holder.Current or Build. All methods are safe for
// concurrent use.
type Snapshot struct {
	stopped, watchAddresses bool

	version uint64
	builtAt time.Time
	stats   Stats
	issues  []Issue

	keys      map[string]*Key
	keysByID  map[string]*Key
	orgs      map[string]*Org
	teams     map[string]*Team
	provByID  map[string]*Provider
	provBySlg map[orgSlug]*Provider
	models    map[modelKey]*Model
	aliases   map[orgSlug]*Alias
	configs   map[string]*Config
	policies  map[scopeKey]*Policy
	budgets   map[scopeKey][]Budget
	keyShared map[string][]*SharedBudget
	// keyMCP is each key\'s granted MCP servers.
	keyMCP map[string][]*MCPServer
	// guardrails are the switched-on guardrails by what they are aimed at.
	guardrails map[guardrailTarget][]*Guardrail
	// requestTypes are the orgs that label requests.
	requestTypes map[string]*RequestTypes

	// orgModels and orgAliases are the per-org listing indexes, sorted at build.
	orgModels  map[string][]ModelRef
	orgAliases map[string][]*Alias
}

// emptySnapshot is the placeholder held before the first build: version 0, and
// every lookup reports "not found".
func emptySnapshot() *Snapshot { return &Snapshot{} }

// Version is 0 for the empty placeholder, 1 for the first real build, and
// increases by one per successful build.
func (s *Snapshot) Version() uint64 { return s.version }

// BuiltAt is when the snapshot was built (zero for the empty placeholder).
func (s *Snapshot) BuiltAt() time.Time { return s.builtAt }

// Stats returns entity counts.
func (s *Snapshot) Stats() Stats { return s.stats }

// Issues returns the data problems found at build time. Callers must not
// mutate the slice.
func (s *Snapshot) Issues() []Issue { return s.issues }

// KeyByID finds a virtual key by its id. The pointer is the one Key returns.
func (s *Snapshot) KeyByID(id string) (*Key, bool) {
	k, ok := s.keysByID[id]
	return k, ok
}

// Key finds a virtual key by the lowercase hex SHA-256 of the key (see
// secrets.HashKey). Only an exact hash matches.
func (s *Snapshot) Key(hash string) (*Key, bool) {
	k, ok := s.keys[hash]
	return k, ok
}

// MCPServers returns the servers a key was given, by slug. The slice is shared
// with the snapshot and read-only.
func (s *Snapshot) MCPServers(keyID string) []*MCPServer { return s.keyMCP[keyID] }

// Org finds an org by ID.
func (s *Snapshot) Org(id string) (*Org, bool) {
	o, ok := s.orgs[id]
	return o, ok
}

// Team finds a team by ID.
func (s *Snapshot) Team(id string) (*Team, bool) {
	t, ok := s.teams[id]
	return t, ok
}

// Provider finds an enabled provider by org and slug.
func (s *Snapshot) Provider(orgID, slug string) (*Provider, bool) {
	p, ok := s.provBySlg[orgSlug{orgID, slug}]
	return p, ok
}

// ProviderByID finds an enabled provider by ID.
func (s *Snapshot) ProviderByID(id string) (*Provider, bool) {
	p, ok := s.provByID[id]
	return p, ok
}

// Model resolves "provider/model" within an org. The slug splits on the first
// "/" only, so the model name may itself contain "/". Disabled models and
// models of disabled providers are not found.
func (s *Snapshot) Model(orgID, slug string) (*Model, *Provider, bool) {
	provSlug, name, ok := SplitSlug(slug)
	if !ok {
		return nil, nil, false
	}
	p, ok := s.provBySlg[orgSlug{orgID, provSlug}]
	if !ok {
		return nil, nil, false
	}
	m, ok := s.models[modelKey{p.ID, name}]
	if !ok {
		return nil, nil, false
	}
	return m, p, true
}

// Alias finds an alias by org and name.
func (s *Snapshot) Alias(orgID, name string) (*Alias, bool) {
	a, ok := s.aliases[orgSlug{orgID, name}]
	return a, ok
}

// OrgModels returns the enabled models of enabled providers of one org, sorted
// by slug. The slice is shared with the snapshot and read-only.
func (s *Snapshot) OrgModels(orgID string) []ModelRef { return s.orgModels[orgID] }

// OrgAliases returns the org's aliases whose config exists, sorted by name. The
// slice is shared with the snapshot and read-only.
func (s *Snapshot) OrgAliases(orgID string) []*Alias { return s.orgAliases[orgID] }

// buildListing fills the per-org listing indexes from the lookup maps.
func (s *Snapshot) buildListing() {
	s.orgModels = make(map[string][]ModelRef)
	for _, m := range s.models {
		p, ok := s.provByID[m.ProviderID]
		if !ok {
			continue
		}
		s.orgModels[p.OrgID] = append(s.orgModels[p.OrgID], ModelRef{Slug: p.Slug + "/" + m.Name, Model: m, Provider: p})
	}
	for _, refs := range s.orgModels {
		slices.SortFunc(refs, func(a, b ModelRef) int { return strings.Compare(a.Slug, b.Slug) })
	}
	s.orgAliases = make(map[string][]*Alias)
	for _, a := range s.aliases {
		s.orgAliases[a.OrgID] = append(s.orgAliases[a.OrgID], a)
	}
	for _, as := range s.orgAliases {
		slices.SortFunc(as, func(a, b *Alias) int { return strings.Compare(a.Name, b.Name) })
	}
}

// Config finds a routing config by ID.
func (s *Snapshot) Config(id string) (*Config, bool) {
	c, ok := s.configs[id]
	return c, ok
}

// Policy finds the policy attached to one scope.
func (s *Snapshot) Policy(scope store.ScopeType, scopeID string) (*Policy, bool) {
	p, ok := s.policies[scopeKey{scope, scopeID}]
	return p, ok
}

// Budgets returns the budgets attached to one scope in store order. The slice
// is shared with the snapshot and read-only.
func (s *Snapshot) Budgets(scope store.ScopeType, scopeID string) []Budget {
	return s.budgets[scopeKey{scope, scopeID}]
}

// SharedBudgets returns the shared budgets a key draws from. The slice is
// shared with the snapshot and read-only.
func (s *Snapshot) SharedBudgets(keyID string) []*SharedBudget { return s.keyShared[keyID] }

// SplitSlug splits "provider/model" on the first "/" only, so
// "huggingface/meta-llama/Llama-3.1-8B" gives ("huggingface",
// "meta-llama/Llama-3.1-8B"). ok is false when there is no "/" or either side
// is empty.
func SplitSlug(slug string) (provider, model string, ok bool) {
	provider, model, found := strings.Cut(slug, "/")
	if !found || provider == "" || model == "" {
		return "", "", false
	}
	return provider, model, true
}

// TrafficStopped reports whether an admin has stopped all model traffic.
func (s *Snapshot) TrafficStopped() bool { return s.stopped }

// WatchAddresses reports whether auto-protect wants caller networks noted.
func (s *Snapshot) WatchAddresses() bool { return s.watchAddresses }
