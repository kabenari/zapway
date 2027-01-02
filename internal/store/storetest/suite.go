// Package storetest is the behaviour suite every store.Store backend must
// pass. SQLite and Postgres both run it.
//
// The suite documents the store contract. It also states that the request
// path never calls the store: only the snapshot builder, the admin API and the
// async usage writer do.
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// Factory returns a fresh, empty, migrated store that stamps rows with clock,
// and registers its cleanup with t.
type Factory func(t *testing.T, clock func() time.Time) store.Store

// Run executes the shared suite against stores made by newStore.
func Run(t *testing.T, newStore Factory) {
	t.Helper()
	for _, tc := range suite {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if f, isFailure := r.(failure); isFailure {
					t.Fatalf("unexpected error: %v", f.err)
				} else if r != nil {
					panic(r)
				}
			}()
			tc.fn(t, newEnv(t, newStore))
		})
	}
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var epoch = time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)

// env is one subtest's store, clock and context.
type env struct {
	t     *testing.T
	ctx   context.Context
	s     store.Store
	clock *fakeClock
}

func newEnv(t *testing.T, newStore Factory) *env {
	t.Helper()
	clock := &fakeClock{now: epoch}
	return &env{t: t, ctx: t.Context(), s: newStore(t, clock.Now), clock: clock}
}

// base is the fixture most subtests start from.
type base struct {
	org      store.Org
	user     store.User
	team     store.Team
	provider store.Provider
	config   store.Config
}

func (e *env) base() base {
	e.t.Helper()
	var b base
	b.org = must(e.s.CreateOrg(e.ctx, store.Org{Slug: "acme", Name: "Acme"}))
	b.user = must(e.s.CreateUser(e.ctx, store.User{OrgID: b.org.ID, Email: "alice@example.com", Name: "Alice", Role: store.RoleAdmin}))
	b.team = must(e.s.CreateTeam(e.ctx, store.Team{OrgID: b.org.ID, Slug: "core", Name: "Core"}))
	b.provider = must(e.s.CreateProvider(e.ctx, store.Provider{OrgID: b.org.ID, Slug: "azure-prod", Type: "azure_openai", Name: "Azure", Enabled: true}))
	b.config = must(e.s.CreateConfig(e.ctx, store.Config{OrgID: b.org.ID, Name: "default", Body: json.RawMessage(`{"strategy":"single"}`)}))
	return b
}

func (e *env) key(b base, hash string) store.VirtualKey {
	e.t.Helper()
	return must(e.s.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, Name: "k-" + hash, KeyHash: hash, KeyPrefix: "gw-" + hash[:2]}))
}

// failure is the panic value must and ok use, so a call such as
// must(s.CreateOrg(...)) can unwrap a (value, error) pair. Run recovers it and
// fails the subtest. Code that runs inside a nested t.Run or a goroutine must
// not call must or ok.
type failure struct{ err error }

func must[T any](v T, err error) T {
	if err != nil {
		panic(failure{err})
	}
	return v
}

func ok(err error) {
	if err != nil {
		panic(failure{err})
	}
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want errors.Is %v", err, target)
	}
}

func eq[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

func str(s string) *string { return &s }

type testCase struct {
	name string
	fn   func(t *testing.T, e *env)
}

var suite = []testCase{
	// CRUD round trips.
	{"crud orgs", crudOrgs},
	{"provider limits", providerLimits},
	{"provider commitments", providerCommitments},
	{"crud users", crudUsers},
	{"crud teams", crudTeams},
	{"crud team_members", crudTeamMembers},
	{"crud virtual_keys", crudKeys},
	{"crud service_accounts", crudServiceAccounts},
	{"crud providers", crudProviders},
	{"crud provider_credentials", crudCredentials},
	{"crud models", crudModels},
	{"crud aliases", crudAliases},
	{"crud configs", crudConfigs},
	{"crud policies", crudPolicies},
	{"crud budgets", crudBudgets},

	// Create, get, update and delete semantics.
	{"create assigns id and timestamps when unset", createAssigns},
	{"explicit id is kept", explicitID},
	{"get missing returns ErrNotFound", getMissing},
	{"update missing returns ErrNotFound", updateMissing},
	{"delete missing returns ErrNotFound", deleteMissing},

	// Uniqueness.
	{"duplicate org slug returns ErrConflict", dupOrgSlug},
	{"duplicate user email per org returns ErrConflict", dupUserEmail},
	{"duplicate key hash returns ErrConflict", dupKeyHash},
	{"same provider slug in two orgs is allowed", sameSlugTwoOrgs},

	// Validation.
	{"slug with slash rejected with ErrInvalid", slugWithSlash},
	{"model name with slash accepted", modelNameSlash},
	{"invalid role rejected", invalidRole},
	{"invalid scope_type rejected", invalidScope},
	{"invalid JSON body rejected", invalidJSON},

	// Foreign keys.
	{"create user in missing org returns ErrReference", userMissingOrg},
	{"delete config referenced by alias returns ErrReference", deleteConfigReferenced},
	{"delete provider cascades to credentials and models", deleteProviderCascade},
	{"delete team cascades memberships", deleteTeamCascade},

	// Scope cleanup.
	{"delete team removes its policy and budgets", scopeCleanupTeam},
	{"delete key removes its policy and budgets", scopeCleanupKey},
	{"a shared budget or its provider in use is not deleted", sharedBudgets},
	{"a budget alert is claimed once until released", budgetAlerts},
	{"response affinities are upserted, listed, pruned and deleted", responseAffinities},
	{"security findings are deduplicated, resolved, dismissed and pruned", securityFindings},
	{"hourly usage sums total rows by hour", hourlyUsage},
	{"an advisory feed is saved and replaced", advisoryFeeds},
	{"model listings and alerts are saved", modelWatch},
	{"datasets keep immutable versions and cascade on delete", datasetStore},
	{"benchmark cells start once and go with their dataset", benchmarkStore},
	{"guardrails keep their targets and counts", guardrailStore},
	{"alerts are published, claimed and resolved once", alertStore},
	{"request types, their labels and the daily cap", requestTypeStore},
	{"route picks are listed, totalled and pruned", routePickStore},
	{"delete org removes its policy and budgets", scopeCleanupOrg},
	{"delete org with children fails and keeps its policy", deleteOrgWithChildren},

	{"key lookup by hash returns the key, and a prefix-only lookup does not exist", keyLookup},
	{"upsert policy replaces body in place", upsertPolicyInPlace},
	{"upsert budget keeps spent when limit changes", upsertBudgetKeepsSpent},
	{"update config bumps version", updateConfigBumps},
	{"save budget spend persists spent and reset without touching limit", saveBudgetSpendPersists},
	{"save budget spend skips rows that no longer exist", saveBudgetSpendSkipsMissing},
	{"save budget spend rejects negative spent", saveBudgetSpendNegative},
	{"save budget spend does not emit a change signal", saveBudgetSpendNoSignal},
	{"upsert budget keeps spent written by save", upsertBudgetKeepsSavedSpend},

	// Settings.
	{"settings set then get", settingsSetGet},
	{"settings set overwrites", settingsOverwrite},
	{"settings get missing returns ErrNotFound", settingsMissing},

	// Audit.
	{"audit append and list filters by action and time window", auditFilters},
	{"audit limit is honoured, newest first", auditLimit},
	{"audit filters by org and resource, pages by cursor, prunes", auditPageAndPrune},

	// Usage rollups.
	{"usage upsert into new bucket inserts", usageInsert},
	{"usage upsert same dimensions adds counters and histogram buckets", usageAdds},
	{"usage different tag creates separate row", usageTag},
	{"usage bucket_start is truncated to granularity", usageTruncate},
	{"usage list filters by granularity and range", usageList},
	{"usage batch upsert is atomic", usageAtomic},
	{"usage_rollups survives parent deletion", usageSurvivesDeletion},

	// Transactions.
	{"InTx commits on nil", txCommit},
	{"InTx rolls back on error and on panic", txRollback},
	{"InTx supports create key and credential atomically", txKeyAndCredential},

	{"InTx stays usable after a failed write", txAfterFailedWrite},
	{"text a backend cannot store is not fatal", unstorableText},

	{"list is ordered by created_at then id", listOrdering},
}

func crudOrgs(t *testing.T, e *env) {
	o := must(e.s.CreateOrg(e.ctx, store.Org{Slug: "acme", Name: "Acme"}))
	eq(t, "CreatedAt", o.CreatedAt, epoch)
	eq(t, "UpdatedAt", o.UpdatedAt, epoch)
	eq(t, "GetOrg", must(e.s.GetOrg(e.ctx, o.ID)), o)
	eq(t, "GetOrgBySlug", must(e.s.GetOrgBySlug(e.ctx, "acme")), o)
	eq(t, "ListOrgs", must(e.s.ListOrgs(e.ctx)), []store.Org{o})

	e.clock.Advance(time.Minute)
	u := must(e.s.UpdateOrg(e.ctx, store.Org{ID: o.ID, Slug: "acme-2", Name: "Acme Two"}))
	eq(t, "slug", u.Slug, "acme-2")
	eq(t, "name", u.Name, "Acme Two")
	eq(t, "CreatedAt kept", u.CreatedAt, epoch)
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Minute))

	ok(e.s.DeleteOrg(e.ctx, o.ID))
	_, err := e.s.GetOrg(e.ctx, o.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudUsers(t *testing.T, e *env) {
	b := e.base()
	u := must(e.s.CreateUser(e.ctx, store.User{ //nolint:gosec // G101: an opaque test fixture, not a credential
		OrgID: b.org.ID, Email: "Bob@Example.COM", Name: "Bob", Role: store.RoleMember,
		ExternalID: "sub-1", PasswordHash: "opaque-hash",
	}))
	eq(t, "email lower-cased", u.Email, "bob@example.com")
	eq(t, "auth source defaults to local", u.AuthSource, "local")
	eq(t, "role", u.Role, store.RoleMember)
	eq(t, "ExternalID", u.ExternalID, "sub-1")
	eq(t, "PasswordHash", u.PasswordHash, "opaque-hash")
	if !u.LastLoginAt.IsZero() {
		t.Fatalf("LastLoginAt = %v, want zero", u.LastLoginAt)
	}
	eq(t, "GetUser", must(e.s.GetUser(e.ctx, u.ID)), u)
	eq(t, "GetUserByEmail is case-insensitive", must(e.s.GetUserByEmail(e.ctx, b.org.ID, "BOB@example.com")), u)
	eq(t, "ListUsers count", len(must(e.s.ListUsers(e.ctx, b.org.ID))), 2)

	login := epoch.Add(time.Hour)
	ok(e.s.TouchUserLogin(e.ctx, u.ID, login))
	eq(t, "LastLoginAt", must(e.s.GetUser(e.ctx, u.ID)).LastLoginAt, login)

	e.clock.Advance(time.Minute)
	upd := must(e.s.UpdateUser(e.ctx, store.User{ID: u.ID, Email: "bob2@example.com", Name: "Bobby", Role: store.RoleViewer, Disabled: true, AuthSource: "oidc", ExternalID: "sub-2"}))
	eq(t, "Role", upd.Role, store.RoleViewer)
	eq(t, "Disabled", upd.Disabled, true)
	eq(t, "AuthSource", upd.AuthSource, "oidc")
	eq(t, "UpdatedAt", upd.UpdatedAt, epoch.Add(time.Minute))
	eq(t, "LastLoginAt survives update", upd.LastLoginAt, login)

	ok(e.s.DeleteUser(e.ctx, u.ID))
	_, err := e.s.GetUser(e.ctx, u.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudTeams(t *testing.T, e *env) {
	b := e.base()
	eq(t, "GetTeam", must(e.s.GetTeam(e.ctx, b.team.ID)), b.team)
	eq(t, "ListTeams", must(e.s.ListTeams(e.ctx, b.org.ID)), []store.Team{b.team})
	e.clock.Advance(time.Second)
	u := must(e.s.UpdateTeam(e.ctx, store.Team{ID: b.team.ID, Slug: "platform", Name: "Platform"}))
	eq(t, "slug", u.Slug, "platform")
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Second))
	ok(e.s.DeleteTeam(e.ctx, b.team.ID))
	_, err := e.s.GetTeam(e.ctx, b.team.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudTeamMembers(t *testing.T, e *env) {
	b := e.base()
	m := must(e.s.AddTeamMember(e.ctx, store.TeamMember{TeamID: b.team.ID, UserID: b.user.ID}))
	eq(t, "role defaults to member", m.Role, store.RoleMember)
	eq(t, "CreatedAt", m.CreatedAt, epoch)
	eq(t, "ListTeamMembers", must(e.s.ListTeamMembers(e.ctx, b.team.ID)), []store.TeamMember{m})
	eq(t, "ListUserTeams", must(e.s.ListUserTeams(e.ctx, b.user.ID)), []store.Team{b.team})

	_, err := e.s.AddTeamMember(e.ctx, store.TeamMember{TeamID: b.team.ID, UserID: b.user.ID})
	wantErr(t, err, store.ErrConflict)
	_, err = e.s.AddTeamMember(e.ctx, store.TeamMember{TeamID: "team_missing", UserID: b.user.ID})
	wantErr(t, err, store.ErrReference)

	ok(e.s.RemoveTeamMember(e.ctx, b.team.ID, b.user.ID))
	eq(t, "members after remove", len(must(e.s.ListTeamMembers(e.ctx, b.team.ID))), 0)
	wantErr(t, e.s.RemoveTeamMember(e.ctx, b.team.ID, b.user.ID), store.ErrNotFound)
}

func crudKeys(t *testing.T, e *env) {
	b := e.base()
	expires := epoch.Add(24 * time.Hour)
	k := must(e.s.CreateVirtualKey(e.ctx, store.VirtualKey{
		OrgID: b.org.ID, Name: "ci", KeyHash: "hash-1", KeyPrefix: "gw-a1b2c3",
		UserID: str(b.user.ID), TeamID: str(b.team.ID), ConfigID: str(b.config.ID),
		Metadata: json.RawMessage(`{"env":"ci"}`), ExpiresAt: expires,
	}))
	eq(t, "UserID", k.UserID, str(b.user.ID))
	eq(t, "TeamID", k.TeamID, str(b.team.ID))
	eq(t, "ConfigID", k.ConfigID, str(b.config.ID))
	eq(t, "Metadata", string(k.Metadata), `{"env":"ci"}`)
	eq(t, "ExpiresAt", k.ExpiresAt, expires)
	eq(t, "GetVirtualKey", must(e.s.GetVirtualKey(e.ctx, k.ID)), k)
	eq(t, "ListVirtualKeys", must(e.s.ListVirtualKeys(e.ctx, b.org.ID)), []store.VirtualKey{k})

	plain := e.key(b, "hash-2")
	if plain.UserID != nil || plain.TeamID != nil || plain.ConfigID != nil || !plain.ExpiresAt.IsZero() {
		t.Fatalf("optional fields should be nil/zero: %+v", plain)
	}

	e.clock.Advance(time.Minute)
	upd := must(e.s.UpdateVirtualKey(e.ctx, store.VirtualKey{ID: k.ID, Name: "ci-2", KeyHash: "hash-1", KeyPrefix: "gw-a1b2c3", Disabled: true}))
	eq(t, "Disabled", upd.Disabled, true)
	if upd.UserID != nil || upd.TeamID != nil || upd.ConfigID != nil {
		t.Fatalf("update should clear optional references: %+v", upd)
	}
	eq(t, "UpdatedAt", upd.UpdatedAt, epoch.Add(time.Minute))

	ok(e.s.DeleteVirtualKey(e.ctx, k.ID))
	_, err := e.s.GetVirtualKey(e.ctx, k.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudProviders(t *testing.T, e *env) {
	b := e.base()
	p := must(e.s.CreateProvider(e.ctx, store.Provider{
		OrgID: b.org.ID, Slug: "openai", Type: "openai", Name: "OpenAI", BaseURL: "https://api.example.test/v1",
		Settings: json.RawMessage(`{"region":"eu"}`), Enabled: true,
	}))
	eq(t, "BaseURL", p.BaseURL, "https://api.example.test/v1")
	eq(t, "Settings", string(p.Settings), `{"region":"eu"}`)
	eq(t, "Enabled", p.Enabled, true)
	eq(t, "GetProvider", must(e.s.GetProvider(e.ctx, p.ID)), p)
	eq(t, "GetProviderBySlug", must(e.s.GetProviderBySlug(e.ctx, b.org.ID, "openai")), p)
	eq(t, "ListProviders count", len(must(e.s.ListProviders(e.ctx, b.org.ID))), 2)

	e.clock.Advance(time.Minute)
	u := must(e.s.UpdateProvider(e.ctx, store.Provider{ID: p.ID, Slug: "openai-eu", Type: "openai", Name: "OpenAI EU", Enabled: false}))
	eq(t, "Slug", u.Slug, "openai-eu")
	eq(t, "Enabled", u.Enabled, false)
	eq(t, "Settings default", string(u.Settings), `{}`)
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Minute))

	ok(e.s.DeleteProvider(e.ctx, p.ID))
	_, err := e.s.GetProvider(e.ctx, p.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudCredentials(t *testing.T, e *env) {
	b := e.base()
	c := must(e.s.CreateCredential(e.ctx, store.ProviderCredential{ProviderID: b.provider.ID, Label: "primary", Ciphertext: "v1:abc", Enabled: true}))
	eq(t, "Ciphertext round-trips", c.Ciphertext, "v1:abc")
	eq(t, "KeyVersion defaults to 1", c.KeyVersion, 1)
	eq(t, "Weight defaults to 1", c.Weight, 1)
	eq(t, "GetCredential", must(e.s.GetCredential(e.ctx, c.ID)), c)
	eq(t, "ListCredentials", must(e.s.ListCredentials(e.ctx, b.provider.ID)), []store.ProviderCredential{c})
	eq(t, "ListAllCredentials", must(e.s.ListAllCredentials(e.ctx)), []store.ProviderCredential{c})

	e.clock.Advance(time.Minute)
	u := must(e.s.UpdateCredential(e.ctx, store.ProviderCredential{ID: c.ID, Label: "rotated", Ciphertext: "v2:def", KeyVersion: 2, Weight: 5, Enabled: false}))
	eq(t, "Ciphertext", u.Ciphertext, "v2:def")
	eq(t, "KeyVersion", u.KeyVersion, 2)
	eq(t, "Weight", u.Weight, 5)
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Minute))

	_, err := e.s.CreateCredential(e.ctx, store.ProviderCredential{ProviderID: b.provider.ID, Label: "empty"})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateCredential(e.ctx, store.ProviderCredential{ProviderID: "prov_missing", Ciphertext: "x"})
	wantErr(t, err, store.ErrReference)

	ok(e.s.DeleteCredential(e.ctx, c.ID))
	_, err = e.s.GetCredential(e.ctx, c.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudModels(t *testing.T, e *env) {
	b := e.base()
	m := must(e.s.CreateModel(e.ctx, store.Model{
		ProviderID: b.provider.ID, Name: "gpt-5.1", UpstreamID: "my-deployment",
		PricingOverride: json.RawMessage(`{"input":1}`), Capabilities: json.RawMessage(`{"tools":true}`), Enabled: true,
	}))
	eq(t, "UpstreamID", m.UpstreamID, "my-deployment")
	eq(t, "PricingOverride", string(m.PricingOverride), `{"input":1}`)
	eq(t, "Capabilities", string(m.Capabilities), `{"tools":true}`)
	eq(t, "GetModel", must(e.s.GetModel(e.ctx, m.ID)), m)
	eq(t, "ListModels", must(e.s.ListModels(e.ctx, b.provider.ID)), []store.Model{m})
	eq(t, "ListAllModels", must(e.s.ListAllModels(e.ctx)), []store.Model{m})

	e.clock.Advance(time.Minute)
	u := must(e.s.UpdateModel(e.ctx, store.Model{ID: m.ID, Name: "gpt-5.2", UpstreamID: "other", Enabled: false}))
	eq(t, "Name", u.Name, "gpt-5.2")
	eq(t, "Enabled", u.Enabled, false)
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Minute))

	_, err := e.s.CreateModel(e.ctx, store.Model{ProviderID: b.provider.ID, Name: "gpt-5.2"})
	wantErr(t, err, store.ErrConflict)

	ok(e.s.DeleteModel(e.ctx, m.ID))
	_, err = e.s.GetModel(e.ctx, m.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudAliases(t *testing.T, e *env) {
	b := e.base()
	other := must(e.s.CreateConfig(e.ctx, store.Config{OrgID: b.org.ID, Name: "other"}))
	a := must(e.s.CreateAlias(e.ctx, store.Alias{OrgID: b.org.ID, Name: "fast", ConfigID: b.config.ID}))
	eq(t, "GetAlias", must(e.s.GetAlias(e.ctx, a.ID)), a)
	eq(t, "ListAliases", must(e.s.ListAliases(e.ctx, b.org.ID)), []store.Alias{a})

	e.clock.Advance(time.Minute)
	u := must(e.s.UpdateAlias(e.ctx, store.Alias{ID: a.ID, Name: "faster", ConfigID: other.ID}))
	eq(t, "Name", u.Name, "faster")
	eq(t, "ConfigID", u.ConfigID, other.ID)
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Minute))

	_, err := e.s.CreateAlias(e.ctx, store.Alias{OrgID: b.org.ID, Name: "x", ConfigID: "cfg_missing"})
	wantErr(t, err, store.ErrReference)

	ok(e.s.DeleteAlias(e.ctx, a.ID))
	_, err = e.s.GetAlias(e.ctx, a.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudConfigs(t *testing.T, e *env) {
	b := e.base()
	eq(t, "Version starts at 1", b.config.Version, 1)
	eq(t, "Body", string(b.config.Body), `{"strategy":"single"}`)
	eq(t, "GetConfig", must(e.s.GetConfig(e.ctx, b.config.ID)), b.config)
	eq(t, "ListConfigs", must(e.s.ListConfigs(e.ctx, b.org.ID)), []store.Config{b.config})

	e.clock.Advance(time.Minute)
	u := must(e.s.UpdateConfig(e.ctx, store.Config{ID: b.config.ID, Name: "renamed", Body: json.RawMessage(`{"strategy":"fallback"}`)}))
	eq(t, "Name", u.Name, "renamed")
	eq(t, "Body", string(u.Body), `{"strategy":"fallback"}`)
	eq(t, "UpdatedAt", u.UpdatedAt, epoch.Add(time.Minute))

	ok(e.s.DeleteConfig(e.ctx, b.config.ID))
	_, err := e.s.GetConfig(e.ctx, b.config.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudPolicies(t *testing.T, e *env) {
	b := e.base()
	p := must(e.s.UpsertPolicy(e.ctx, store.ScopeOrg, b.org.ID, json.RawMessage(`{"allow":["gpt-*"]}`)))
	eq(t, "ScopeType", p.ScopeType, store.ScopeOrg)
	eq(t, "Body", string(p.Body), `{"allow":["gpt-*"]}`)
	eq(t, "CreatedAt", p.CreatedAt, epoch)
	eq(t, "GetPolicy", must(e.s.GetPolicy(e.ctx, store.ScopeOrg, b.org.ID)), p)
	eq(t, "ListPolicies", must(e.s.ListPolicies(e.ctx)), []store.Policy{p})
	ok(e.s.DeletePolicy(e.ctx, store.ScopeOrg, b.org.ID))
	_, err := e.s.GetPolicy(e.ctx, store.ScopeOrg, b.org.ID)
	wantErr(t, err, store.ErrNotFound)
}

func crudBudgets(t *testing.T, e *env) {
	b := e.base()
	reset := epoch.Add(24 * time.Hour)
	bud := must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeTeam, ScopeID: b.team.ID, Period: store.PeriodMonthly, LimitNanoUSD: 5_000_000_000, SpentNanoUSD: 7, ResetAt: reset}))
	eq(t, "LimitNanoUSD", bud.LimitNanoUSD, int64(5_000_000_000))
	eq(t, "SpentNanoUSD", bud.SpentNanoUSD, int64(7))
	eq(t, "ResetAt", bud.ResetAt, reset)
	eq(t, "GetBudget", must(e.s.GetBudget(e.ctx, store.ScopeTeam, b.team.ID, store.PeriodMonthly)), bud)
	eq(t, "ListBudgets", must(e.s.ListBudgets(e.ctx)), []store.Budget{bud})
	ok(e.s.DeleteBudget(e.ctx, store.ScopeTeam, b.team.ID, store.PeriodMonthly))
	_, err := e.s.GetBudget(e.ctx, store.ScopeTeam, b.team.ID, store.PeriodMonthly)
	wantErr(t, err, store.ErrNotFound)

	_, err = e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeTeam, ScopeID: b.team.ID, Period: "yearly"})
	wantErr(t, err, store.ErrInvalid)
}

func createAssigns(t *testing.T, e *env) {
	o := must(e.s.CreateOrg(e.ctx, store.Org{Slug: "acme", Name: "Acme"}))
	if o.ID == "" {
		t.Fatal("ID not assigned")
	}
	eq(t, "CreatedAt", o.CreatedAt, epoch)
	eq(t, "UpdatedAt", o.UpdatedAt, epoch)
}

func explicitID(t *testing.T, e *env) {
	o := must(e.s.CreateOrg(e.ctx, store.Org{ID: "org_fixed", Slug: "acme", Name: "Acme"}))
	eq(t, "ID", o.ID, "org_fixed")
}

func getMissing(t *testing.T, e *env) {
	b := e.base()
	ctx, s := e.ctx, e.s
	gets := map[string]func() error{
		"org":        func() error { _, err := s.GetOrg(ctx, "x"); return err },
		"org slug":   func() error { _, err := s.GetOrgBySlug(ctx, "x"); return err },
		"user":       func() error { _, err := s.GetUser(ctx, "x"); return err },
		"user email": func() error { _, err := s.GetUserByEmail(ctx, b.org.ID, "no@example.com"); return err },
		"team":       func() error { _, err := s.GetTeam(ctx, "x"); return err },
		"key":        func() error { _, err := s.GetVirtualKey(ctx, "x"); return err },
		"key hash":   func() error { _, err := s.GetVirtualKeyByHash(ctx, "x"); return err },
		"provider":   func() error { _, err := s.GetProvider(ctx, "x"); return err },
		"provider slug": func() error {
			_, err := s.GetProviderBySlug(ctx, b.org.ID, "x")
			return err
		},
		"credential": func() error { _, err := s.GetCredential(ctx, "x"); return err },
		"model":      func() error { _, err := s.GetModel(ctx, "x"); return err },
		"alias":      func() error { _, err := s.GetAlias(ctx, "x"); return err },
		"config":     func() error { _, err := s.GetConfig(ctx, "x"); return err },
		"policy":     func() error { _, err := s.GetPolicy(ctx, store.ScopeOrg, "x"); return err },
		"budget": func() error {
			_, err := s.GetBudget(ctx, store.ScopeOrg, "x", store.PeriodTotal)
			return err
		},
	}
	for name, get := range gets {
		t.Run(name, func(t *testing.T) { wantErr(t, get(), store.ErrNotFound) })
	}
}

func updateMissing(t *testing.T, e *env) {
	ctx, s := e.ctx, e.s
	updates := map[string]func() error{
		"org": func() error { _, err := s.UpdateOrg(ctx, store.Org{ID: "x", Slug: "a", Name: "A"}); return err },
		"user": func() error {
			_, err := s.UpdateUser(ctx, store.User{ID: "x", Email: "a@b.c", Role: store.RoleAdmin})
			return err
		},
		"team": func() error { _, err := s.UpdateTeam(ctx, store.Team{ID: "x", Slug: "a"}); return err },
		"key": func() error {
			_, err := s.UpdateVirtualKey(ctx, store.VirtualKey{ID: "x", KeyHash: "h", KeyPrefix: "p"})
			return err
		},
		"provider": func() error {
			_, err := s.UpdateProvider(ctx, store.Provider{ID: "x", Slug: "a", Type: "t"})
			return err
		},
		"credential": func() error {
			_, err := s.UpdateCredential(ctx, store.ProviderCredential{ID: "x", Ciphertext: "c"})
			return err
		},
		"model":  func() error { _, err := s.UpdateModel(ctx, store.Model{ID: "x", Name: "m"}); return err },
		"alias":  func() error { _, err := s.UpdateAlias(ctx, store.Alias{ID: "x", Name: "a", ConfigID: "c"}); return err },
		"config": func() error { _, err := s.UpdateConfig(ctx, store.Config{ID: "x", Name: "c"}); return err },
		"touch":  func() error { return s.TouchUserLogin(ctx, "x", epoch) },
	}
	for name, update := range updates {
		t.Run(name, func(t *testing.T) { wantErr(t, update(), store.ErrNotFound) })
	}
}

func deleteMissing(t *testing.T, e *env) {
	ctx, s := e.ctx, e.s
	deletes := map[string]func() error{
		"org":        func() error { return s.DeleteOrg(ctx, "x") },
		"user":       func() error { return s.DeleteUser(ctx, "x") },
		"team":       func() error { return s.DeleteTeam(ctx, "x") },
		"key":        func() error { return s.DeleteVirtualKey(ctx, "x") },
		"provider":   func() error { return s.DeleteProvider(ctx, "x") },
		"credential": func() error { return s.DeleteCredential(ctx, "x") },
		"model":      func() error { return s.DeleteModel(ctx, "x") },
		"alias":      func() error { return s.DeleteAlias(ctx, "x") },
		"config":     func() error { return s.DeleteConfig(ctx, "x") },
		"policy":     func() error { return s.DeletePolicy(ctx, store.ScopeOrg, "x") },
		"budget":     func() error { return s.DeleteBudget(ctx, store.ScopeOrg, "x", store.PeriodTotal) },
	}
	for name, del := range deletes {
		t.Run(name, func(t *testing.T) { wantErr(t, del(), store.ErrNotFound) })
	}
}

func dupOrgSlug(t *testing.T, e *env) {
	must(e.s.CreateOrg(e.ctx, store.Org{Slug: "acme", Name: "Acme"}))
	_, err := e.s.CreateOrg(e.ctx, store.Org{Slug: "acme", Name: "Other"})
	wantErr(t, err, store.ErrConflict)
}

func dupUserEmail(t *testing.T, e *env) {
	b := e.base()
	_, err := e.s.CreateUser(e.ctx, store.User{OrgID: b.org.ID, Email: "ALICE@example.com", Name: "Dup", Role: store.RoleMember})
	wantErr(t, err, store.ErrConflict)
}

func dupKeyHash(t *testing.T, e *env) {
	b := e.base()
	e.key(b, "same-hash")
	_, err := e.s.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, Name: "dup", KeyHash: "same-hash", KeyPrefix: "gw-xx"})
	wantErr(t, err, store.ErrConflict)
}

func sameSlugTwoOrgs(t *testing.T, e *env) {
	b := e.base()
	other := must(e.s.CreateOrg(e.ctx, store.Org{Slug: "other", Name: "Other"}))
	must(e.s.CreateProvider(e.ctx, store.Provider{OrgID: other.ID, Slug: b.provider.Slug, Type: "openai", Name: "Same slug"}))
}

func slugWithSlash(t *testing.T, e *env) {
	b := e.base()
	_, err := e.s.CreateProvider(e.ctx, store.Provider{OrgID: b.org.ID, Slug: "a/b", Type: "openai"})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateAlias(e.ctx, store.Alias{OrgID: b.org.ID, Name: "a/b", ConfigID: b.config.ID})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateOrg(e.ctx, store.Org{Slug: "a/b", Name: "x"})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateTeam(e.ctx, store.Team{OrgID: b.org.ID, Slug: "a/b"})
	wantErr(t, err, store.ErrInvalid)
}

func modelNameSlash(t *testing.T, e *env) {
	b := e.base()
	m := must(e.s.CreateModel(e.ctx, store.Model{ProviderID: b.provider.ID, Name: "meta-llama/Llama-3.1-8B", UpstreamID: "x"}))
	eq(t, "Name", m.Name, "meta-llama/Llama-3.1-8B")
}

func invalidRole(t *testing.T, e *env) {
	b := e.base()
	_, err := e.s.CreateUser(e.ctx, store.User{OrgID: b.org.ID, Email: "x@example.com", Role: "root"})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.AddTeamMember(e.ctx, store.TeamMember{TeamID: b.team.ID, UserID: b.user.ID, Role: "root"})
	wantErr(t, err, store.ErrInvalid)
}

func invalidScope(t *testing.T, e *env) {
	_, err := e.s.UpsertPolicy(e.ctx, "planet", "x", json.RawMessage(`{}`))
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: "planet", ScopeID: "x", Period: store.PeriodTotal})
	wantErr(t, err, store.ErrInvalid)
}

func invalidJSON(t *testing.T, e *env) {
	b := e.base()
	bad := json.RawMessage(`{not json`)
	_, err := e.s.UpsertPolicy(e.ctx, store.ScopeOrg, b.org.ID, bad)
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateConfig(e.ctx, store.Config{OrgID: b.org.ID, Name: "bad", Body: bad})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateProvider(e.ctx, store.Provider{OrgID: b.org.ID, Slug: "bad", Type: "t", Settings: bad})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h", KeyPrefix: "p", Metadata: bad})
	wantErr(t, err, store.ErrInvalid)
	_, err = e.s.AppendAuditEvent(e.ctx, store.AuditEvent{Action: "a", Detail: bad})
	wantErr(t, err, store.ErrInvalid)
	eq(t, "no policy written", len(must(e.s.ListPolicies(e.ctx))), 0)
}

func userMissingOrg(t *testing.T, e *env) {
	_, err := e.s.CreateUser(e.ctx, store.User{OrgID: "org_missing", Email: "x@example.com", Role: store.RoleAdmin})
	wantErr(t, err, store.ErrReference)
}

func deleteConfigReferenced(t *testing.T, e *env) {
	b := e.base()
	must(e.s.CreateAlias(e.ctx, store.Alias{OrgID: b.org.ID, Name: "fast", ConfigID: b.config.ID}))
	wantErr(t, e.s.DeleteConfig(e.ctx, b.config.ID), store.ErrReference)
	must(e.s.GetConfig(e.ctx, b.config.ID))

	// A virtual key that points at a config also blocks its deletion.
	other := must(e.s.CreateConfig(e.ctx, store.Config{OrgID: b.org.ID, Name: "other"}))
	must(e.s.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h", KeyPrefix: "p", ConfigID: str(other.ID)}))
	wantErr(t, e.s.DeleteConfig(e.ctx, other.ID), store.ErrReference)
}

func deleteProviderCascade(t *testing.T, e *env) {
	b := e.base()
	c := must(e.s.CreateCredential(e.ctx, store.ProviderCredential{ProviderID: b.provider.ID, Ciphertext: "x", Enabled: true}))
	m := must(e.s.CreateModel(e.ctx, store.Model{ProviderID: b.provider.ID, Name: "m", Enabled: true}))
	ok(e.s.DeleteProvider(e.ctx, b.provider.ID))
	_, err := e.s.GetCredential(e.ctx, c.ID)
	wantErr(t, err, store.ErrNotFound)
	_, err = e.s.GetModel(e.ctx, m.ID)
	wantErr(t, err, store.ErrNotFound)
}

func deleteTeamCascade(t *testing.T, e *env) {
	b := e.base()
	must(e.s.AddTeamMember(e.ctx, store.TeamMember{TeamID: b.team.ID, UserID: b.user.ID}))
	ok(e.s.DeleteTeam(e.ctx, b.team.ID))
	eq(t, "user teams", len(must(e.s.ListUserTeams(e.ctx, b.user.ID))), 0)
	eq(t, "members", len(must(e.s.ListTeamMembers(e.ctx, b.team.ID))), 0)
}

// sharedBudgets: a budget or provider in use cannot be deleted, and deleting
// releases what it held.
func sharedBudgets(t *testing.T, e *env) {
	b := e.base()
	k := e.key(b, "hash-1")
	sb := must(e.s.CreateSharedBudget(e.ctx, store.SharedBudget{OrgID: b.org.ID, Name: "team", ProviderID: &b.provider.ID}))
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeShared, ScopeID: sb.ID, Period: store.PeriodMonthly, LimitNanoUSD: 1}))
	_, err := e.s.CreateSharedBudget(e.ctx, store.SharedBudget{OrgID: b.org.ID, Name: "team"})
	wantErr(t, err, store.ErrConflict)
	ok(e.s.SetKeySharedBudgets(e.ctx, k.ID, []string{sb.ID}))
	eq(t, "attachments", must(e.s.ListSharedBudgetAttachments(e.ctx)), []store.SharedBudgetAttachment{{KeyID: k.ID, BudgetID: sb.ID}})

	wantErr(t, e.s.DeleteSharedBudget(e.ctx, sb.ID), store.ErrReference)
	wantErr(t, e.s.DeleteProvider(e.ctx, b.provider.ID), store.ErrReference)
	eq(t, "budget rows after refused delete", len(must(e.s.ListBudgets(e.ctx))), 1)

	ok(e.s.DeleteVirtualKey(e.ctx, k.ID))
	eq(t, "attachments of a deleted key", len(must(e.s.ListSharedBudgetAttachments(e.ctx))), 0)
	eq(t, "name", must(e.s.RenameSharedBudget(e.ctx, sb.ID, "squad")).Name, "squad")
	ok(e.s.DeleteSharedBudget(e.ctx, sb.ID))
	assertScopeGone(t, e, store.ScopeShared, sb.ID)
	eq(t, "shared budgets", len(must(e.s.ListSharedBudgets(e.ctx, b.org.ID))), 0)
	ok(e.s.DeleteProvider(e.ctx, b.provider.ID))
}

// seedScope attaches a policy and a budget to a scope.
func seedScope(t *testing.T, e *env, scope store.ScopeType, id string) {
	t.Helper()
	must(e.s.UpsertPolicy(e.ctx, scope, id, json.RawMessage(`{}`)))
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: scope, ScopeID: id, Period: store.PeriodDaily, LimitNanoUSD: 1}))
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: scope, ScopeID: id, Period: store.PeriodMonthly, LimitNanoUSD: 2}))
}

// assertScopeGone checks that no policy or budget remains for the scope.
func assertScopeGone(t *testing.T, e *env, scope store.ScopeType, id string) {
	t.Helper()
	_, err := e.s.GetPolicy(e.ctx, scope, id)
	wantErr(t, err, store.ErrNotFound)
	for _, bud := range must(e.s.ListBudgets(e.ctx)) {
		if bud.ScopeType == scope && bud.ScopeID == id {
			t.Fatalf("budget %+v survived deletion of its scope", bud)
		}
	}
}

func scopeCleanupTeam(t *testing.T, e *env) {
	b := e.base()
	seedScope(t, e, store.ScopeTeam, b.team.ID)
	seedScope(t, e, store.ScopeOrg, b.org.ID) // must not be touched
	ok(e.s.DeleteTeam(e.ctx, b.team.ID))
	assertScopeGone(t, e, store.ScopeTeam, b.team.ID)
	must(e.s.GetPolicy(e.ctx, store.ScopeOrg, b.org.ID))
}

func scopeCleanupKey(t *testing.T, e *env) {
	b := e.base()
	k := e.key(b, "hash-1")
	seedScope(t, e, store.ScopeKey, k.ID)
	ok(e.s.DeleteVirtualKey(e.ctx, k.ID))
	assertScopeGone(t, e, store.ScopeKey, k.ID)
}

func scopeCleanupOrg(t *testing.T, e *env) {
	o := must(e.s.CreateOrg(e.ctx, store.Org{Slug: "solo", Name: "Solo"}))
	seedScope(t, e, store.ScopeOrg, o.ID)
	ok(e.s.DeleteOrg(e.ctx, o.ID))
	assertScopeGone(t, e, store.ScopeOrg, o.ID)
}

func deleteOrgWithChildren(t *testing.T, e *env) {
	b := e.base()
	seedScope(t, e, store.ScopeOrg, b.org.ID)
	wantErr(t, e.s.DeleteOrg(e.ctx, b.org.ID), store.ErrReference)
	must(e.s.GetOrg(e.ctx, b.org.ID))
	must(e.s.GetPolicy(e.ctx, store.ScopeOrg, b.org.ID))
	eq(t, "budgets kept", len(must(e.s.ListBudgets(e.ctx))), 2)
}

func keyLookup(t *testing.T, e *env) {
	b := e.base()
	k := e.key(b, "0123456789abcdef")
	eq(t, "by hash", must(e.s.GetVirtualKeyByHash(e.ctx, "0123456789abcdef")).ID, k.ID)
	_, err := e.s.GetVirtualKeyByHash(e.ctx, k.KeyPrefix)
	wantErr(t, err, store.ErrNotFound)
	_, err = e.s.GetVirtualKeyByHash(e.ctx, "0123456789abcde")
	wantErr(t, err, store.ErrNotFound)
	_, err = e.s.GetVirtualKeyByHash(e.ctx, "")
	wantErr(t, err, store.ErrNotFound)
}

func upsertPolicyInPlace(t *testing.T, e *env) {
	b := e.base()
	first := must(e.s.UpsertPolicy(e.ctx, store.ScopeOrg, b.org.ID, json.RawMessage(`{"v":1}`)))
	e.clock.Advance(time.Minute)
	second := must(e.s.UpsertPolicy(e.ctx, store.ScopeOrg, b.org.ID, json.RawMessage(`{"v":2}`)))
	eq(t, "ID is kept", second.ID, first.ID)
	eq(t, "Body replaced", string(second.Body), `{"v":2}`)
	eq(t, "CreatedAt kept", second.CreatedAt, first.CreatedAt)
	eq(t, "UpdatedAt", second.UpdatedAt, epoch.Add(time.Minute))
	eq(t, "row count", len(must(e.s.ListPolicies(e.ctx))), 1)
}

func upsertBudgetKeepsSpent(t *testing.T, e *env) {
	b := e.base()
	reset := epoch.Add(time.Hour)
	first := must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 100, SpentNanoUSD: 40, ResetAt: reset}))
	second := must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 500}))
	eq(t, "ID is kept", second.ID, first.ID)
	eq(t, "limit changed", second.LimitNanoUSD, int64(500))
	eq(t, "spent kept", second.SpentNanoUSD, int64(40))
	eq(t, "reset kept", second.ResetAt, reset)
	eq(t, "row count", len(must(e.s.ListBudgets(e.ctx))), 1)
}

func saveBudgetSpendPersists(t *testing.T, e *env) {
	b := e.base()
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 100}))
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodMonthly, LimitNanoUSD: 900}))
	reset := epoch.Add(2 * time.Hour)
	ok(e.s.SaveBudgetSpend(e.ctx, []store.BudgetSpend{
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: 42, ResetAt: reset},
	}))
	got := must(e.s.GetBudget(e.ctx, store.ScopeOrg, b.org.ID, store.PeriodDaily))
	eq(t, "spent", got.SpentNanoUSD, int64(42))
	eq(t, "reset", got.ResetAt, reset)
	eq(t, "limit untouched", got.LimitNanoUSD, int64(100))
	other := must(e.s.GetBudget(e.ctx, store.ScopeOrg, b.org.ID, store.PeriodMonthly))
	eq(t, "other period spent", other.SpentNanoUSD, int64(0))

	// A zero reset time clears the stored one.
	ok(e.s.SaveBudgetSpend(e.ctx, []store.BudgetSpend{
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: 43},
	}))
	got = must(e.s.GetBudget(e.ctx, store.ScopeOrg, b.org.ID, store.PeriodDaily))
	eq(t, "spent after second save", got.SpentNanoUSD, int64(43))
	eq(t, "reset cleared", got.ResetAt.IsZero(), true)
}

func saveBudgetSpendSkipsMissing(t *testing.T, e *env) {
	b := e.base()
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 100}))
	ok(e.s.SaveBudgetSpend(e.ctx, []store.BudgetSpend{
		{ScopeType: store.ScopeOrg, ScopeID: "gone", Period: store.PeriodDaily, SpentNanoUSD: 5},
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: 7},
	}))
	eq(t, "spent", must(e.s.GetBudget(e.ctx, store.ScopeOrg, b.org.ID, store.PeriodDaily)).SpentNanoUSD, int64(7))
	eq(t, "row count", len(must(e.s.ListBudgets(e.ctx))), 1)
	ok(e.s.SaveBudgetSpend(e.ctx, nil))
}

func saveBudgetSpendNegative(t *testing.T, e *env) {
	b := e.base()
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 100, SpentNanoUSD: 9}))
	err := e.s.SaveBudgetSpend(e.ctx, []store.BudgetSpend{
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: 1},
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: -1},
	})
	wantErr(t, err, store.ErrInvalid)
	eq(t, "nothing written", must(e.s.GetBudget(e.ctx, store.ScopeOrg, b.org.ID, store.PeriodDaily)).SpentNanoUSD, int64(9))
}

func saveBudgetSpendNoSignal(t *testing.T, e *env) {
	b := e.base()
	ch := e.s.Changes(e.ctx)
	drain := func() {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}
	pending := func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	drain() // base() writes signal too
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 100}))
	if !pending() {
		t.Fatal("UpsertBudget emitted no change signal")
	}
	ok(e.s.SaveBudgetSpend(e.ctx, []store.BudgetSpend{
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: 3},
	}))
	if pending() {
		t.Fatal("SaveBudgetSpend emitted a change signal")
	}
}

func upsertBudgetKeepsSavedSpend(t *testing.T, e *env) {
	b := e.base()
	must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 100}))
	reset := epoch.Add(time.Hour)
	ok(e.s.SaveBudgetSpend(e.ctx, []store.BudgetSpend{
		{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, SpentNanoUSD: 60, ResetAt: reset},
	}))
	got := must(e.s.UpsertBudget(e.ctx, store.Budget{ScopeType: store.ScopeOrg, ScopeID: b.org.ID, Period: store.PeriodDaily, LimitNanoUSD: 500}))
	eq(t, "limit changed", got.LimitNanoUSD, int64(500))
	eq(t, "spent kept", got.SpentNanoUSD, int64(60))
	eq(t, "reset kept", got.ResetAt, reset)
}

func updateConfigBumps(t *testing.T, e *env) {
	b := e.base()
	v2 := must(e.s.UpdateConfig(e.ctx, store.Config{ID: b.config.ID, Name: "default", Body: json.RawMessage(`{}`)}))
	eq(t, "version after first update", v2.Version, 2)
	v3 := must(e.s.UpdateConfig(e.ctx, store.Config{ID: b.config.ID, Name: "default", Body: json.RawMessage(`{}`)}))
	eq(t, "version after second update", v3.Version, 3)
}

func settingsSetGet(t *testing.T, e *env) {
	ok(e.s.SetSetting(e.ctx, "instance.name", "zapway"))
	eq(t, "value", must(e.s.GetSetting(e.ctx, "instance.name")), "zapway")
	ok(e.s.SetSetting(e.ctx, "b", "2"))
	eq(t, "ListSettings", must(e.s.ListSettings(e.ctx)), map[string]string{"instance.name": "zapway", "b": "2"})
}

func settingsOverwrite(t *testing.T, e *env) {
	ok(e.s.SetSetting(e.ctx, "k", "v1"))
	ok(e.s.SetSetting(e.ctx, "k", "v2"))
	eq(t, "value", must(e.s.GetSetting(e.ctx, "k")), "v2")
	eq(t, "row count", len(must(e.s.ListSettings(e.ctx))), 1)
}

func settingsMissing(t *testing.T, e *env) {
	_, err := e.s.GetSetting(e.ctx, "nope")
	wantErr(t, err, store.ErrNotFound)
}

func auditFilters(t *testing.T, e *env) {
	var ids []string
	for i, action := range []string{"key.create", "key.delete", "key.create", "provider.create"} {
		ev := must(e.s.AppendAuditEvent(e.ctx, store.AuditEvent{
			TS: epoch.Add(time.Duration(i) * time.Minute), ActorType: "user", ActorID: "usr_1", Action: action,
			ResourceType: "key", ResourceID: "key_1", Detail: json.RawMessage(`{"n":1}`), IP: "10.0.0.1",
		}))
		ids = append(ids, ev.ID)
	}
	all := must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{}))
	eq(t, "all newest first", []string{all[0].ID, all[3].ID}, []string{ids[3], ids[0]})
	eq(t, "round trip", all[3].Detail, json.RawMessage(`{"n":1}`))
	eq(t, "IP", all[3].IP, "10.0.0.1")
	eq(t, "TS", all[3].TS, epoch)

	creates := must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{Action: "key.create"}))
	eq(t, "filter by action", []string{creates[0].ID, creates[1].ID}, []string{ids[2], ids[0]})

	window := must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{Since: epoch.Add(time.Minute), Until: epoch.Add(3 * time.Minute)}))
	eq(t, "time window [since, until)", []string{window[0].ID, window[1].ID}, []string{ids[2], ids[1]})
	eq(t, "window size", len(window), 2)

	eq(t, "other actor", len(must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{ActorID: "usr_2"}))), 0)
	eq(t, "own actor", len(must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{ActorID: "usr_1"}))), 4)
}

func auditLimit(t *testing.T, e *env) {
	var last string
	for i := range 5 {
		last = must(e.s.AppendAuditEvent(e.ctx, store.AuditEvent{TS: epoch.Add(time.Duration(i) * time.Second), Action: "a"})).ID
	}
	got := must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{Limit: 2}))
	eq(t, "len", len(got), 2)
	eq(t, "newest first", got[0].ID, last)
}

func rollup(g store.Granularity, at time.Time) store.UsageRollup {
	return store.UsageRollup{
		Granularity: g, BucketStart: at, KeyID: "key_1", UserID: "usr_1", TeamID: "team_1", Provider: "openai", Model: "gpt-5.1", Status: 200,
		Requests: 1, CacheHits: 0, InputTokens: 10, OutputTokens: 20, CachedTokens: 3, CostNanoUSD: 1_500, LatencyMsSum: 120,
		LatencyBuckets: [10]int64{0, 1, 0, 0, 0, 0, 0, 0, 0, 0},
	}
}

func usageInsert(t *testing.T, e *env) {
	r := rollup(store.GranularityMinute, epoch)
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{r}))
	got := must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))
	r.BucketStart = epoch.Truncate(time.Minute) // stored truncated to the granularity
	eq(t, "rows", got, []store.UsageRollup{r})
}

func usageAdds(t *testing.T, e *env) {
	a := rollup(store.GranularityMinute, epoch)
	b := a
	b.CacheHits = 2
	b.LatencyBuckets = [10]int64{1, 0, 0, 0, 0, 0, 0, 0, 0, 4}
	b.BucketStart = epoch.Add(30 * time.Second) // same minute bucket
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{a}))
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{b}))

	got := must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))
	eq(t, "row count", len(got), 1)
	want := a
	want.BucketStart = epoch.Truncate(time.Minute)
	want.Requests, want.CacheHits = 2, 2
	want.InputTokens, want.OutputTokens, want.CachedTokens = 20, 40, 6
	want.CostNanoUSD, want.LatencyMsSum = 3_000, 240
	want.LatencyBuckets = [10]int64{1, 1, 0, 0, 0, 0, 0, 0, 0, 4}
	eq(t, "summed row", got[0], want)
}

func usageTag(t *testing.T, e *env) {
	a := rollup(store.GranularityHour, epoch)
	b := a
	b.Tag = "team-a"
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{a, b}))
	eq(t, "rows", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))), 2)
}

func usageTruncate(t *testing.T, e *env) {
	at := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	tests := []struct {
		g    store.Granularity
		want time.Time
	}{
		{store.GranularityMinute, time.Date(2025, 3, 4, 5, 6, 0, 0, time.UTC)},
		{store.GranularityHour, time.Date(2025, 3, 4, 5, 0, 0, 0, time.UTC)},
		{store.GranularityDay, time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{rollup(tt.g, at)}))
		got := must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{Granularity: tt.g}))
		eq(t, string(tt.g)+" rows", len(got), 1)
		eq(t, string(tt.g)+" BucketStart", got[0].BucketStart, tt.want)
	}
	// A non-UTC input truncates in UTC.
	zone := time.FixedZone("x", 5*3600+1800)
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{rollup(store.GranularityDay, time.Date(2025, 6, 1, 1, 0, 0, 0, zone))}))
	rows := must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{Granularity: store.GranularityDay, From: time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)}))
	eq(t, "zone rows", len(rows), 1)
	eq(t, "zone BucketStart", rows[0].BucketStart, time.Date(2025, 5, 31, 0, 0, 0, 0, time.UTC))
}

func usageList(t *testing.T, e *env) {
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{
		rollup(store.GranularityMinute, epoch),
		rollup(store.GranularityMinute, epoch.Add(time.Minute)),
		rollup(store.GranularityMinute, epoch.Add(2*time.Minute)),
		rollup(store.GranularityHour, epoch),
	}))
	eq(t, "minute only", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{Granularity: store.GranularityMinute}))), 3)
	eq(t, "hour only", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{Granularity: store.GranularityHour}))), 1)
	eq(t, "all", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))), 4)
	// The first bucket is epoch truncated to the minute; [From, To) is half-open.
	from := epoch.Truncate(time.Minute).Add(time.Minute)
	got := must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{Granularity: store.GranularityMinute, From: from, To: from.Add(time.Minute)}))
	eq(t, "range rows", len(got), 1)
	eq(t, "range BucketStart", got[0].BucketStart, from)
	_, err := e.s.ListUsageRollups(e.ctx, store.RollupFilter{Granularity: "week"})
	wantErr(t, err, store.ErrInvalid)
}

func usageAtomic(t *testing.T, e *env) {
	good := rollup(store.GranularityMinute, epoch)
	bad := rollup("week", epoch)
	wantErr(t, e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{good, bad}), store.ErrInvalid)
	eq(t, "nothing written", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))), 0)

	neg := rollup(store.GranularityMinute, epoch)
	neg.Requests = -1
	wantErr(t, e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{good, neg}), store.ErrInvalid)
	eq(t, "nothing written for negative counter", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))), 0)
}

func usageSurvivesDeletion(t *testing.T, e *env) {
	b := e.base()
	k := e.key(b, "hash-1")
	r := rollup(store.GranularityMinute, epoch)
	r.KeyID, r.TeamID, r.UserID = k.ID, b.team.ID, b.user.ID
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{r}))
	ok(e.s.DeleteVirtualKey(e.ctx, k.ID))
	ok(e.s.DeleteTeam(e.ctx, b.team.ID))
	ok(e.s.DeleteUser(e.ctx, b.user.ID))
	eq(t, "rollup rows", len(must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))), 1)
}

func txCommit(t *testing.T, e *env) {
	b := e.base()
	var id string
	ok(e.s.InTx(e.ctx, func(tx store.Store) error {
		k, err := tx.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h", KeyPrefix: "p"})
		if err != nil {
			return err
		}
		id = k.ID
		// The view reads its own uncommitted writes.
		_, err = tx.GetVirtualKey(e.ctx, id)
		return err
	}))
	must(e.s.GetVirtualKey(e.ctx, id))
}

func txRollback(t *testing.T, e *env) {
	b := e.base()
	boom := errors.New("boom")
	var errID string
	err := e.s.InTx(e.ctx, func(tx store.Store) error {
		k, err := tx.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h1", KeyPrefix: "p"})
		if err != nil {
			return err
		}
		errID = k.ID
		return boom
	})
	wantErr(t, err, boom)
	_, err = e.s.GetVirtualKey(e.ctx, errID)
	wantErr(t, err, store.ErrNotFound)

	var panicID string
	func() {
		defer func() {
			if r := recover(); r != "kaboom" {
				t.Fatalf("recover() = %v, want the panic to propagate", r)
			}
		}()
		_ = e.s.InTx(e.ctx, func(tx store.Store) error {
			k, err := tx.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h2", KeyPrefix: "p"})
			if err != nil {
				return err
			}
			panicID = k.ID
			panic("kaboom")
		})
	}()
	_, err = e.s.GetVirtualKey(e.ctx, panicID)
	wantErr(t, err, store.ErrNotFound)

	// The store is still usable after a panic inside a transaction.
	e.key(b, "h3")
}

func txKeyAndCredential(t *testing.T, e *env) {
	b := e.base()
	var keyID, credID string
	ok(e.s.InTx(e.ctx, func(tx store.Store) error {
		k, err := tx.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h", KeyPrefix: "p"})
		if err != nil {
			return err
		}
		c, err := tx.CreateCredential(e.ctx, store.ProviderCredential{ProviderID: b.provider.ID, Ciphertext: "x", Enabled: true})
		keyID, credID = k.ID, c.ID
		return err
	}))
	must(e.s.GetVirtualKey(e.ctx, keyID))
	must(e.s.GetCredential(e.ctx, credID))

	// When the second write fails, the first one is rolled back too.
	err := e.s.InTx(e.ctx, func(tx store.Store) error {
		if _, err := tx.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, KeyHash: "h-second", KeyPrefix: "p"}); err != nil {
			return err
		}
		_, err := tx.CreateCredential(e.ctx, store.ProviderCredential{ProviderID: "prov_missing", Ciphertext: "x"})
		return err
	})
	wantErr(t, err, store.ErrReference)
	_, err = e.s.GetVirtualKeyByHash(e.ctx, "h-second")
	wantErr(t, err, store.ErrNotFound)
}

func txAfterFailedWrite(t *testing.T, e *env) {
	b := e.base()
	ok(e.s.InTx(e.ctx, func(tx store.Store) error {
		_, err := tx.CreateTeam(e.ctx, store.Team{OrgID: b.org.ID, Slug: b.team.Slug})
		wantErr(t, err, store.ErrConflict)
		wantErr(t, tx.DeleteConfig(e.ctx, "cfg_missing"), store.ErrNotFound)
		_, err = tx.CreateTeam(e.ctx, store.Team{OrgID: b.org.ID, Slug: "second"})
		return err
	}))
	eq(t, "teams", len(must(e.s.ListTeams(e.ctx, b.org.ID))), 2)
}

// Rollup dimensions come partly from clients, and a login email wholly.
func unstorableText(t *testing.T, e *env) {
	b := e.base()
	r := rollup(store.GranularityMinute, epoch)
	r.Tag, r.Model = "env=a\x00b", "m\xff"
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{r}))
	got := must(e.s.ListUsageRollups(e.ctx, store.RollupFilter{}))
	eq(t, "tag", got[0].Tag, "env=ab")
	eq(t, "model", got[0].Model, "m\uFFFD")
	_, err := e.s.GetUserByEmail(e.ctx, b.org.ID, "a\x00@example.com")
	wantErr(t, err, store.ErrNotFound)
}

func listOrdering(t *testing.T, e *env) {
	newest := must(e.s.CreateOrg(e.ctx, store.Org{ID: "org_a", Slug: "a", Name: "A", CreatedAt: epoch.Add(time.Hour)}))
	tieB := must(e.s.CreateOrg(e.ctx, store.Org{ID: "org_c", Slug: "c", Name: "C", CreatedAt: epoch}))
	tieA := must(e.s.CreateOrg(e.ctx, store.Org{ID: "org_b", Slug: "b", Name: "B", CreatedAt: epoch}))
	got := must(e.s.ListOrgs(e.ctx))
	eq(t, "order", []string{got[0].ID, got[1].ID, got[2].ID}, []string{tieA.ID, tieB.ID, newest.ID})
}

func crudServiceAccounts(t *testing.T, e *env) {
	b := e.base()
	sa := must(e.s.CreateServiceAccount(e.ctx, store.ServiceAccount{OrgID: b.org.ID, TeamID: b.team.ID, Name: "ci", CreatedBy: "usr_gone"}))
	eq(t, "GetServiceAccount", must(e.s.GetServiceAccount(e.ctx, sa.ID)), sa)
	_, err := e.s.CreateServiceAccount(e.ctx, store.ServiceAccount{OrgID: b.org.ID, TeamID: b.team.ID, Name: "ci"})
	wantErr(t, err, store.ErrConflict)

	sa.Name, sa.Disabled = "deploy", true
	got := must(e.s.UpdateServiceAccount(e.ctx, sa))
	eq(t, "ListServiceAccounts", must(e.s.ListServiceAccounts(e.ctx, b.org.ID)), []store.ServiceAccount{got})

	k := must(e.s.CreateVirtualKey(e.ctx, store.VirtualKey{OrgID: b.org.ID, Name: "k", KeyHash: "sa-hash", KeyPrefix: "gw-sa",
		TeamID: &b.team.ID, ServiceAccountID: &sa.ID}))
	eq(t, "key account", must(e.s.GetVirtualKey(e.ctx, k.ID)).ServiceAccountID, &sa.ID)
	wantErr(t, e.s.DeleteServiceAccount(e.ctx, sa.ID), store.ErrReference)

	seedScope(t, e, store.ScopeServiceAccount, sa.ID)
	ok(e.s.DeleteVirtualKey(e.ctx, k.ID))
	ok(e.s.DeleteServiceAccount(e.ctx, sa.ID))
	assertScopeGone(t, e, store.ScopeServiceAccount, sa.ID)
}

func auditPageAndPrune(t *testing.T, e *env) {
	var ids []string
	for i := range 4 {
		// Two events share a timestamp, so the cursor must break the tie by id.
		ids = append(ids, must(e.s.AppendAuditEvent(e.ctx, store.AuditEvent{
			TS: epoch.Add(time.Duration(i/2) * time.Hour), OrgID: "org_1", Action: "a",
			ResourceType: "key", ResourceID: fmt.Sprintf("key_%d", i),
		})).ID)
	}
	must(e.s.AppendAuditEvent(e.ctx, store.AuditEvent{TS: epoch, OrgID: "org_2", Action: "a"}))
	eq(t, "org", len(must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{OrgID: "org_1"}))), 4)
	eq(t, "resource", len(must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{ResourceType: "key", ResourceID: "key_2"}))), 1)

	var paged []string
	f := store.AuditFilter{OrgID: "org_1", Limit: 1}
	for range len(ids) + 1 {
		page := must(e.s.ListAuditEvents(e.ctx, f))
		if len(page) == 0 {
			break
		}
		paged = append(paged, page[0].ID)
		f.BeforeTS, f.BeforeID = page[0].TS, page[0].ID
	}
	slices.Sort(paged)
	slices.Sort(ids)
	eq(t, "paged ids", strings.Join(paged, ","), strings.Join(ids, ","))

	if err := e.s.DeleteAuditEventsBefore(e.ctx, epoch.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	eq(t, "after prune", len(must(e.s.ListAuditEvents(e.ctx, store.AuditFilter{}))), 2)
}

func budgetAlerts(t *testing.T, e *env) {
	a := store.BudgetAlert{ScopeType: store.ScopeKey, ScopeID: "key_x", Period: store.PeriodDaily,
		ResetAt: time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC), Threshold: 50}
	claim := func(a store.BudgetAlert, want bool) {
		t.Helper()
		got, err := e.s.ClaimBudgetAlert(e.ctx, a)
		if err != nil || got != want {
			t.Fatalf("ClaimBudgetAlert(%+v) = %v, %v, want %v", a, got, err, want)
		}
	}
	claim(a, true)
	claim(a, false)
	other := a
	other.Threshold = 80
	claim(other, true)
	other = a
	other.ResetAt = a.ResetAt.AddDate(0, 0, 1)
	claim(other, true)
	if err := e.s.ReleaseBudgetAlert(e.ctx, a); err != nil {
		t.Fatal(err)
	}
	claim(a, true)
}

func securityFindings(t *testing.T, e *env) {
	f := store.SecurityFinding{OrgID: "org_x", DedupKey: "k1", Kind: "cost_spike", Severity: store.SeverityLow,
		Title: "one", LastSeen: epoch}
	save := func() {
		t.Helper()
		if err := e.s.SaveSecurityFinding(e.ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	list := func(status store.FindingStatus) []store.SecurityFinding {
		t.Helper()
		return must(e.s.ListSecurityFindings(e.ctx, "org_x", status, 10))
	}
	save()
	id := list("")[0].ID
	f.Title, f.LastSeen = "two", epoch.Add(time.Hour)
	save()
	got := list(store.FindingOpen)
	eq(t, "rows", len(got), 1)
	eq(t, "title", got[0].Title, "two")
	eq(t, "id kept", got[0].ID, id)
	eq(t, "first seen kept", got[0].FirstSeen, epoch)

	if err := e.s.ResolveSecurityFinding(e.ctx, "org_x", id); err != nil {
		t.Fatal(err)
	}
	eq(t, "resolved", len(list(store.FindingResolved)), 1)
	save()
	eq(t, "reopened", len(list(store.FindingOpen)), 1)
	if err := e.s.SetSecurityFindingStatus(e.ctx, "org_x", id, store.FindingDismissed); err != nil {
		t.Fatal(err)
	}
	save()
	if err := e.s.ResolveSecurityFinding(e.ctx, "org_x", id); err != nil {
		t.Fatal(err)
	}
	eq(t, "stays dismissed", len(list(store.FindingDismissed)), 1)
	if err := e.s.SetSecurityFindingStatus(e.ctx, "other", id, store.FindingOpen); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another org's finding: %v", err)
	}
	if err := e.s.PruneSecurityFindings(e.ctx, epoch.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	eq(t, "pruned", len(list("")), 0)
}

func advisoryFeeds(t *testing.T, e *env) {
	f := store.AdvisoryFeed{Source: "osv-go", AttemptedAt: epoch.Truncate(time.Millisecond), Error: "down"}
	save := func() store.AdvisoryFeed {
		t.Helper()
		if err := e.s.SaveAdvisoryFeed(e.ctx, f); err != nil {
			t.Fatal(err)
		}
		got := must(e.s.ListAdvisoryFeeds(e.ctx))
		eq(t, "rows", len(got), 1)
		return got[0]
	}
	got := save()
	eq(t, "never fetched", got.FetchedAt.IsZero(), true)
	eq(t, "empty list", string(got.Advisories), "[]")
	f.FetchedAt, f.Error, f.Advisories = f.AttemptedAt, "", []byte(`[{"id":"x"}]`)
	got = save()
	eq(t, "fetched", got.FetchedAt, f.FetchedAt)
	eq(t, "advisories", string(got.Advisories), `[{"id":"x"}]`)
}

func modelWatch(t *testing.T, e *env) {
	l := store.ModelListing{Source: "prov_x", Fingerprint: "a", AttemptedAt: epoch.Truncate(time.Millisecond), Unsupported: true}
	save := func() store.ModelListing {
		t.Helper()
		if err := e.s.SaveModelListing(e.ctx, l); err != nil {
			t.Fatal(err)
		}
		got := must(e.s.ListModelListings(e.ctx))
		eq(t, "rows", len(got), 1)
		return got[0]
	}
	got := save()
	eq(t, "never fetched", got.FetchedAt.IsZero(), true)
	eq(t, "unsupported", got.Unsupported, true)
	eq(t, "empty list", string(got.Models), "[]")
	l.FetchedAt, l.Unsupported, l.Models = l.AttemptedAt, false, []byte(`[{"id":"x"}]`)
	got = save()
	eq(t, "fetched", got.FetchedAt, l.FetchedAt)
	eq(t, "models", string(got.Models), `[{"id":"x"}]`)
	if err := e.s.DeleteModelListing(e.ctx, "prov_x"); err != nil {
		t.Fatal(err)
	}
	eq(t, "deleted", len(must(e.s.ListModelListings(e.ctx))), 0)

	claim := func(stage string) bool { return must(e.s.ClaimModelAlert(e.ctx, "p", stage)) }
	eq(t, "first", claim("30"), true)
	eq(t, "again", claim("30"), false)
	eq(t, "next stage", claim("7"), true)
	if err := e.s.ReleaseModelAlert(e.ctx, "p", "30"); err != nil {
		t.Fatal(err)
	}
	eq(t, "after release", claim("30"), true)
}

func hourlyUsage(t *testing.T, e *env) {
	row := func(at time.Duration, tag string) store.UsageRollup {
		return store.UsageRollup{Granularity: store.GranularityMinute, BucketStart: epoch.Truncate(time.Hour).Add(at),
			KeyID: "key_x", Provider: "p", Model: "m", Status: 200, Tag: tag, Requests: 2, CostNanoUSD: 5}
	}
	other := row(time.Minute, "")
	other.TeamID = "team_x"
	if err := e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{row(0, ""), other, row(0, "a=b"), row(time.Hour, "")}); err != nil {
		t.Fatal(err)
	}
	from := epoch.Truncate(time.Hour)
	got := must(e.s.ListHourlyUsage(e.ctx, from, from.Add(2*time.Hour)))
	eq(t, "rows", len(got), 2)
	eq(t, "first", got[0], store.HourlyUsage{Hour: from, KeyID: "key_x", Provider: "p", Model: "m", Status: 200, Requests: 4, CostNanoUSD: 10})
	eq(t, "second hour", got[1].Hour, from.Add(time.Hour))
}

func responseAffinities(t *testing.T, e *env) {
	row := func(key, id string, ttl time.Duration) store.ResponseAffinity {
		return store.ResponseAffinity{ResponseRef: store.ResponseRef{KeyID: key, ResponseID: id}, OrgID: "org_x",
			ProviderID: "prov_x", CredentialID: "cred_x", Slug: "p/m", Tokens: 9, ExpiresAt: epoch.Add(ttl)}
	}
	save := func(put []store.ResponseAffinity, del []store.ResponseRef) {
		t.Helper()
		if err := e.s.SaveResponseAffinities(e.ctx, put, del); err != nil {
			t.Fatal(err)
		}
	}
	list := func(limit int) []store.ResponseAffinity {
		t.Helper()
		got, err := e.s.ListResponseAffinities(e.ctx, epoch, limit)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	a, b := row("key_a", "resp_1", time.Hour), row("key_b", "resp_1", 2*time.Hour)
	save([]store.ResponseAffinity{a, b, row("key_a", "old", -time.Hour)}, nil)
	a.Tokens = 11
	save([]store.ResponseAffinity{a}, nil)
	if got := list(10); !reflect.DeepEqual(got, []store.ResponseAffinity{b, a}) {
		t.Fatalf("list = %+v", got)
	}
	if got := list(1); len(got) != 1 || got[0].KeyID != "key_b" {
		t.Fatalf("limited list = %+v", got)
	}
	if err := e.s.PruneResponseAffinities(e.ctx, epoch.Add(90*time.Minute)); err != nil {
		t.Fatal(err)
	}
	save(nil, []store.ResponseRef{{KeyID: "key_a", ResponseID: "resp_1"}})
	if got := list(10); len(got) != 1 || got[0].KeyID != "key_b" {
		t.Fatalf("after prune and delete = %+v", got)
	}
}

// providerLimits covers setting, keeping spend across an edit, saving spend by
// epoch and removal by cascade.
func providerLimits(t *testing.T, e *env) {
	b := e.base()
	cred := must(e.s.CreateCredential(e.ctx, store.ProviderCredential{ID: store.NewID(store.PrefixCredential), ProviderID: b.provider.ID, Label: "one", Ciphertext: "x", KeyVersion: 1, Weight: 1, Enabled: true}))
	whole := must(e.s.SetProviderLimit(e.ctx, store.ProviderLimit{ProviderID: b.provider.ID, RPM: 5, BudgetNanoUSD: 100, Period: store.PeriodDaily}))
	eq(t, "scope id", whole.ScopeID, b.provider.ID)
	must(e.s.SetProviderLimit(e.ctx, store.ProviderLimit{ProviderID: b.provider.ID, CredentialID: cred.ID, TPM: 7}))
	reset := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	ok(e.s.SaveProviderSpend(e.ctx, []store.ProviderSpend{{ScopeID: b.provider.ID, Epoch: whole.BudgetEpoch, SpentNanoUSD: 40, ResetAt: reset}}))
	// A new amount keeps the spend; an old epoch writes nothing.
	again := must(e.s.SetProviderLimit(e.ctx, store.ProviderLimit{ProviderID: b.provider.ID, BudgetNanoUSD: 200, Period: store.PeriodDaily}))
	eq(t, "spend kept", again.SpentNanoUSD, int64(40))
	changed := must(e.s.SetProviderLimit(e.ctx, store.ProviderLimit{ProviderID: b.provider.ID, BudgetNanoUSD: 200, Period: store.PeriodMonthly}))
	eq(t, "spend after a period change", changed.SpentNanoUSD, int64(0))
	ok(e.s.SaveProviderSpend(e.ctx, []store.ProviderSpend{{ScopeID: b.provider.ID, Epoch: whole.BudgetEpoch, SpentNanoUSD: 99, ResetAt: reset}}))
	rows := must(e.s.ListProviderLimits(e.ctx))
	eq(t, "rows", len(rows), 2)
	for _, r := range rows {
		if r.ScopeID == b.provider.ID {
			eq(t, "stale epoch ignored", r.SpentNanoUSD, int64(0))
		}
	}
	// All zero removes a row, and a deleted credential takes its row with it.
	must(e.s.SetProviderLimit(e.ctx, store.ProviderLimit{ProviderID: b.provider.ID}))
	eq(t, "after removal", len(must(e.s.ListProviderLimits(e.ctx))), 1)
	ok(e.s.DeleteCredential(e.ctx, cred.ID))
	eq(t, "after credential delete", len(must(e.s.ListProviderLimits(e.ctx))), 0)
}

// providerCommitments covers set, replace, delete, the cascade with the
// provider, and the cost sum by key and day.
func providerCommitments(t *testing.T, e *env) {
	b := e.base()
	_, err := e.s.GetProviderCommitment(e.ctx, b.provider.ID)
	wantErr(t, err, store.ErrNotFound)
	c := store.ProviderCommitment{ProviderID: b.provider.ID, Kind: store.CommitmentCredit, AmountNanoUSD: 100,
		UsedBeforeNanoUSD: 7, StartsAt: epoch, EndsAt: epoch.Add(48 * time.Hour)}
	got := must(e.s.SetProviderCommitment(e.ctx, c))
	eq(t, "used before", got.UsedBeforeNanoUSD, int64(7))
	eq(t, "ends", got.EndsAt.Equal(c.EndsAt), true)
	c.Kind, c.AmountNanoUSD = store.CommitmentPromised, 200
	must(e.s.SetProviderCommitment(e.ctx, c))
	rows := must(e.s.ListProviderCommitments(e.ctx))
	eq(t, "one per provider", len(rows), 1)
	eq(t, "replaced", rows[0].AmountNanoUSD, int64(200))
	c.EndsAt = c.StartsAt
	_, err = e.s.SetProviderCommitment(e.ctx, c)
	wantErr(t, err, store.ErrInvalid)

	// Costs: by key and day, without the tag rows, other providers and older minutes.
	row := func(at time.Time, key, provider, tag string, cost int64) store.UsageRollup {
		r := rollup(store.GranularityMinute, at)
		r.KeyID, r.Provider, r.Tag, r.CostNanoUSD = key, provider, tag, cost
		return r
	}
	at := time.Date(2025, 3, 4, 5, 6, 0, 0, time.UTC)
	ok(e.s.UpsertUsageRollups(e.ctx, []store.UsageRollup{
		row(at, "k1", "p", "", 5), row(at.Add(time.Hour), "k1", "p", "", 6), row(at.Add(24*time.Hour), "k1", "p", "", 1),
		row(at, "k2", "p", "", 2), row(at, "k1", "p", "a=b", 100), row(at, "k1", "q", "", 100), row(at.Add(-time.Hour), "k1", "p", "", 100),
	}))
	costs := must(e.s.ListProviderCosts(e.ctx, "p", at, at.Add(48*time.Hour)))
	day := time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)
	want := []store.ProviderCost{{KeyID: "k1", Day: day, CostNanoUSD: 11}, {KeyID: "k2", Day: day, CostNanoUSD: 2}, {KeyID: "k1", Day: day.Add(24 * time.Hour), CostNanoUSD: 1}}
	eq(t, "costs", fmt.Sprint(costs), fmt.Sprint(want))

	// Deleted by hand and with its provider.
	ok(e.s.DeleteProviderCommitment(e.ctx, b.provider.ID))
	wantErr(t, e.s.DeleteProviderCommitment(e.ctx, b.provider.ID), store.ErrNotFound)
	c.EndsAt = c.StartsAt.Add(time.Hour)
	must(e.s.SetProviderCommitment(e.ctx, c))
	ok(e.s.DeleteProvider(e.ctx, b.provider.ID))
	eq(t, "after provider delete", len(must(e.s.ListProviderCommitments(e.ctx))), 0)
}
