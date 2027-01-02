// Package store defines the persistence contract for the config store and its
// backends.
//
// The request path never calls any Store method. The store is consumed by the
// snapshot builder, the admin API and the async usage writer only.
package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Sentinel errors. Backends wrap their driver errors with these, so callers
// use errors.Is and never match on messages.
var (
	// ErrNotFound means no row matched.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict means a unique constraint was violated.
	ErrConflict = errors.New("store: already exists")
	// ErrReference means a foreign key was violated: the parent is missing, or
	// the row is still referenced.
	ErrReference = errors.New("store: referenced or missing parent")
	// ErrInvalid means validation failed before any SQL ran.
	ErrInvalid = errors.New("store: invalid input")
)

// ID prefixes used with NewID.
const (
	PrefixOrg        = "org"
	PrefixUser       = "usr"
	PrefixTeam       = "team"
	PrefixKey        = "key"
	PrefixProvider   = "prov"
	PrefixCredential = "cred"
	PrefixModel      = "mdl"
	PrefixAlias      = "als"
	PrefixConfig     = "cfg"
	PrefixPolicy     = "pol"
	PrefixBudget     = "bud"
	PrefixAudit      = "aud"
	PrefixSSO        = "sso"
	PrefixFinding    = "find"
	// PrefixServiceAccount also marks a usage row's user dimension as a
	// service account.
	PrefixServiceAccount = "sa"
)

// NewID returns "<prefix>_<26 random base32 characters>".
func NewID(prefix string) string {
	return prefix + "_" + rand.Text()
}

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidateSlug checks a slug (org, team, provider slug or alias name). Slugs
// never contain "/", because model slugs split on the first "/" only.
func ValidateSlug(s string) error {
	if !slugRE.MatchString(s) {
		return fmt.Errorf("%w: slug %q must match %s", ErrInvalid, s, slugRE)
	}
	return nil
}

// Orgs manages tenants.
type Orgs interface {
	CreateOrg(ctx context.Context, o Org) (Org, error)
	GetOrg(ctx context.Context, id string) (Org, error)
	GetOrgBySlug(ctx context.Context, slug string) (Org, error)
	ListOrgs(ctx context.Context) ([]Org, error)
	UpdateOrg(ctx context.Context, o Org) (Org, error)
	// DeleteOrg also deletes the org's policy and budget rows. It fails with
	// ErrReference while the org still owns other rows.
	DeleteOrg(ctx context.Context, id string) error
}

// Users manages admin-plane users.
type Users interface {
	CreateUser(ctx context.Context, u User) (User, error)
	GetUser(ctx context.Context, id string) (User, error)
	GetUserByEmail(ctx context.Context, orgID, email string) (User, error)
	ListUsers(ctx context.Context, orgID string) ([]User, error)
	UpdateUser(ctx context.Context, u User) (User, error)
	DeleteUser(ctx context.Context, id string) error
	// TouchUserLogin records a login time.
	TouchUserLogin(ctx context.Context, id string, at time.Time) error
}

// Teams manages teams and their members.
type Teams interface {
	CreateTeam(ctx context.Context, t Team) (Team, error)
	GetTeam(ctx context.Context, id string) (Team, error)
	ListTeams(ctx context.Context, orgID string) ([]Team, error)
	UpdateTeam(ctx context.Context, t Team) (Team, error)
	// DeleteTeam also deletes memberships, and the team's policy and budget rows.
	DeleteTeam(ctx context.Context, id string) error
	AddTeamMember(ctx context.Context, m TeamMember) (TeamMember, error)
	RemoveTeamMember(ctx context.Context, teamID, userID string) error
	ListTeamMembers(ctx context.Context, teamID string) ([]TeamMember, error)
	ListUserTeams(ctx context.Context, userID string) ([]Team, error)
}

// ServiceAccounts manages non-human identities.
type ServiceAccounts interface {
	CreateServiceAccount(ctx context.Context, a ServiceAccount) (ServiceAccount, error)
	GetServiceAccount(ctx context.Context, id string) (ServiceAccount, error)
	ListServiceAccounts(ctx context.Context, orgID string) ([]ServiceAccount, error)
	// UpdateServiceAccount changes the name and disabled flag only.
	UpdateServiceAccount(ctx context.Context, a ServiceAccount) (ServiceAccount, error)
	// DeleteServiceAccount also deletes its policy and budget rows. It fails
	// with ErrReference while it still has keys.
	DeleteServiceAccount(ctx context.Context, id string) error
}

// Keys manages virtual keys.
type Keys interface {
	CreateVirtualKey(ctx context.Context, k VirtualKey) (VirtualKey, error)
	GetVirtualKey(ctx context.Context, id string) (VirtualKey, error)
	// GetVirtualKeyByHash matches the exact hash only.
	GetVirtualKeyByHash(ctx context.Context, hash string) (VirtualKey, error)
	ListVirtualKeys(ctx context.Context, orgID string) ([]VirtualKey, error)
	UpdateVirtualKey(ctx context.Context, k VirtualKey) (VirtualKey, error)
	// DeleteVirtualKey also deletes the key's policy and budget rows.
	DeleteVirtualKey(ctx context.Context, id string) error
}

// Providers manages upstream providers.
type Providers interface {
	CreateProvider(ctx context.Context, p Provider) (Provider, error)
	GetProvider(ctx context.Context, id string) (Provider, error)
	GetProviderBySlug(ctx context.Context, orgID, slug string) (Provider, error)
	ListProviders(ctx context.Context, orgID string) ([]Provider, error)
	UpdateProvider(ctx context.Context, p Provider) (Provider, error)
	// DeleteProvider cascades to the provider's credentials and models.
	DeleteProvider(ctx context.Context, id string) error
}

// Credentials manages encrypted provider credentials.
type Credentials interface {
	CreateCredential(ctx context.Context, c ProviderCredential) (ProviderCredential, error)
	GetCredential(ctx context.Context, id string) (ProviderCredential, error)
	ListCredentials(ctx context.Context, providerID string) ([]ProviderCredential, error)
	// ListAllCredentials reads the whole table for the snapshot builder.
	ListAllCredentials(ctx context.Context) ([]ProviderCredential, error)
	UpdateCredential(ctx context.Context, c ProviderCredential) (ProviderCredential, error)
	DeleteCredential(ctx context.Context, id string) error
}

// Models manages provider models.
type Models interface {
	CreateModel(ctx context.Context, m Model) (Model, error)
	GetModel(ctx context.Context, id string) (Model, error)
	ListModels(ctx context.Context, providerID string) ([]Model, error)
	// ListAllModels reads the whole table for the snapshot builder.
	ListAllModels(ctx context.Context) ([]Model, error)
	UpdateModel(ctx context.Context, m Model) (Model, error)
	DeleteModel(ctx context.Context, id string) error
}

// Aliases manages model aliases.
type Aliases interface {
	CreateAlias(ctx context.Context, a Alias) (Alias, error)
	GetAlias(ctx context.Context, id string) (Alias, error)
	ListAliases(ctx context.Context, orgID string) ([]Alias, error)
	UpdateAlias(ctx context.Context, a Alias) (Alias, error)
	DeleteAlias(ctx context.Context, id string) error
}

// Configs manages routing configs.
type Configs interface {
	CreateConfig(ctx context.Context, c Config) (Config, error)
	GetConfig(ctx context.Context, id string) (Config, error)
	ListConfigs(ctx context.Context, orgID string) ([]Config, error)
	// UpdateConfig bumps Version.
	UpdateConfig(ctx context.Context, c Config) (Config, error)
	// DeleteConfig fails with ErrReference while an alias or key uses the config.
	DeleteConfig(ctx context.Context, id string) error
}

// Policies manages per-scope policies.
type Policies interface {
	// UpsertPolicy replaces the body in place, keeping the row's ID.
	UpsertPolicy(ctx context.Context, scopeType ScopeType, scopeID string, body json.RawMessage) (Policy, error)
	GetPolicy(ctx context.Context, scopeType ScopeType, scopeID string) (Policy, error)
	// ListPolicies reads the whole table for the snapshot builder.
	ListPolicies(ctx context.Context) ([]Policy, error)
	DeletePolicy(ctx context.Context, scopeType ScopeType, scopeID string) error
}

// Budgets manages per-scope budgets.
type Budgets interface {
	// UpsertBudget inserts the row, or on conflict changes LimitNanoUSD only:
	// spent and reset time are kept.
	UpsertBudget(ctx context.Context, b Budget) (Budget, error)
	GetBudget(ctx context.Context, scopeType ScopeType, scopeID string, period Period) (Budget, error)
	// ListBudgets reads the whole table for the snapshot builder.
	ListBudgets(ctx context.Context) ([]Budget, error)
	DeleteBudget(ctx context.Context, scopeType ScopeType, scopeID string, period Period) error
	// SaveBudgetSpend sets spent and reset time for the named budgets in one
	// transaction. Rows that no longer exist are skipped without error. The limit
	// is untouched. It does not emit a change signal, so a flush never triggers a
	// snapshot rebuild. Negative spent is ErrInvalid.
	SaveBudgetSpend(ctx context.Context, rows []BudgetSpend) error
}

// ResponseAffinities persists which target holds a stored /v1/responses reply
// (D2). Writes emit no change signal.
type ResponseAffinities interface {
	// SaveResponseAffinities deletes del and upserts put in one transaction.
	SaveResponseAffinities(ctx context.Context, put []ResponseAffinity, del []ResponseRef) error
	// ListResponseAffinities returns up to limit rows that expire after now,
	// latest expiry first.
	ListResponseAffinities(ctx context.Context, now time.Time, limit int) ([]ResponseAffinity, error)
	// PruneResponseAffinities deletes the rows expired at now.
	PruneResponseAffinities(ctx context.Context, now time.Time) error
}

// BudgetAlerts records which budget alerts were sent, so each is sent once.
// Writes emit no change signal.
type BudgetAlerts interface {
	// ClaimBudgetAlert records a and reports true, or reports false when it was
	// already recorded.
	ClaimBudgetAlert(ctx context.Context, a BudgetAlert) (bool, error)
	// ReleaseBudgetAlert forgets a, so it can be claimed again.
	ReleaseBudgetAlert(ctx context.Context, a BudgetAlert) error
}

// Settings is a small key/value table for instance settings.
type Settings interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
	ListSettings(ctx context.Context) (map[string]string, error)
}

// Audit stores administrative audit events. Intended for async callers only.
type Audit interface {
	AppendAuditEvent(ctx context.Context, e AuditEvent) (AuditEvent, error)
	ListAuditEvents(ctx context.Context, f AuditFilter) ([]AuditEvent, error)
	// DeleteAuditEventsBefore removes events older than before (retention).
	DeleteAuditEventsBefore(ctx context.Context, before time.Time) error
}

// Usage stores pre-aggregated usage. Intended for async callers only.
type Usage interface {
	// UpsertUsageRollups adds every counter to the matching row, creating rows
	// as needed. The batch is atomic: one invalid row writes nothing.
	UpsertUsageRollups(ctx context.Context, rows []UsageRollup) error
	ListUsageRollups(ctx context.Context, f RollupFilter) ([]UsageRollup, error)
	// ListProviderCosts sums the cost of calls to the provider slug from
	// from until to, by key and UTC day. Slugs are unique per org only: the caller
	// leaves out the keys of other orgs.
	ListProviderCosts(ctx context.Context, provider string, from, to time.Time) ([]ProviderCost, error)
	// ListHourlyUsage sums the total rows of every key by clock hour,
	// provider, model and status, for hours in [from, to), oldest first.
	ListHourlyUsage(ctx context.Context, from, to time.Time) ([]HourlyUsage, error)
}

// SecurityFindings stores what the security checks found. Writes emit no change
// signal. Intended for async callers only.
type SecurityFindings interface {
	// SaveSecurityFinding inserts f, or updates the row with the same org and
	// DedupKey: severity, title, detail and LastSeen change, FirstSeen stays, a
	// resolved row opens again and a dismissed one stays dismissed.
	SaveSecurityFinding(ctx context.Context, f SecurityFinding) error
	GetSecurityFinding(ctx context.Context, orgID, id string) (SecurityFinding, error)
	// ListSecurityFindings returns up to limit findings, last seen first. An
	// empty status matches all.
	ListSecurityFindings(ctx context.Context, orgID string, status FindingStatus, limit int) ([]SecurityFinding, error)
	SetSecurityFindingStatus(ctx context.Context, orgID, id string, status FindingStatus) error
	// ResolveSecurityFinding marks an open finding resolved. Any other status
	// is left alone.
	ResolveSecurityFinding(ctx context.Context, orgID, id string) error
	// PruneSecurityFindings removes findings last seen before before.
	PruneSecurityFindings(ctx context.Context, before time.Time) error
}

// ModelWatch keeps what the model watch read and sent. Writes emit no change
// signal.
type ModelWatch interface {
	// SaveModelListing inserts or replaces the row of l.Source.
	SaveModelListing(ctx context.Context, l ModelListing) error
	ListModelListings(ctx context.Context) ([]ModelListing, error)
	DeleteModelListing(ctx context.Context, source string) error
	// ClaimModelAlert records a problem stage and reports true, or reports false
	// when it was recorded before.
	ClaimModelAlert(ctx context.Context, problem, stage string) (bool, error)
	// ReleaseModelAlert forgets it, so it can be claimed again.
	ReleaseModelAlert(ctx context.Context, problem, stage string) error
}

// AdvisoryFeeds keeps the downloaded vulnerability advisories. Writes emit no
// change signal. Intended for async callers only.
type AdvisoryFeeds interface {
	// SaveAdvisoryFeed inserts or replaces the row of f.Source.
	SaveAdvisoryFeed(ctx context.Context, f AdvisoryFeed) error
	ListAdvisoryFeeds(ctx context.Context) ([]AdvisoryFeed, error)
}

// Store is the persistence contract. Every List method returns rows ordered by
// created_at, then id. Create methods assign ID, CreatedAt and UpdatedAt when
// unset and return the stored value. Update methods set UpdatedAt and return
// ErrNotFound when no row matched.
type Store interface {
	Orgs
	Users
	Teams
	ServiceAccounts
	Keys
	SharedBudgets
	ProviderLimits
	ProviderCommitments
	LimitPolicies
	RecentRequests
	Providers
	Credentials
	Models
	Aliases
	Configs
	Policies
	Budgets
	BudgetAlerts
	Alerts
	RequestTypes
	ResponseAffinities
	Settings
	Audit
	Usage
	SecurityFindings
	AdvisoryFeeds
	ModelWatch
	Jobs
	MCPServers
	Guardrails
	Skills
	Datasets
	Benchmarks
	Tools
	SkillRuns
	SkillTriggers
	Lockdown
	Protection

	// InTx runs fn against a transactional view. It commits when fn returns
	// nil and rolls back on an error or a panic. Change signals are emitted
	// once, after a successful commit.
	InTx(ctx context.Context, fn func(tx Store) error) error

	// Changes returns a coalesced signal that fires after any committed write
	// to config-store tables. It does not fire for usage rollup, audit event
	// or settings writes. The channel has capacity 1 and sends never block, so
	// a slow subscriber sees at most one pending signal. It is closed when ctx
	// is done or the store is closed.
	Changes(ctx context.Context) <-chan struct{}

	// Ping verifies the database is reachable. Startup and tests only, never
	// from a request path.
	Ping(ctx context.Context) error
	// Close releases the database. It is idempotent.
	Close() error
}
