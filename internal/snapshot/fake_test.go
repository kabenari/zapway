package snapshot

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// fakeData is the table content of a fakeSource.
type fakeData struct {
	requestTypes    []store.RequestTypeSettings
	orgs            []store.Org
	teams           []store.Team
	keys            []store.VirtualKey
	providers       []store.Provider
	creds           []store.ProviderCredential
	models          []store.Model
	aliases         []store.Alias
	configs         []store.Config
	serviceAccounts []store.ServiceAccount
	policies        []store.Policy
	budgets         []store.Budget
	shared          []store.SharedBudget
	attached        []store.SharedBudgetAttachment
	guardrails      []store.Guardrail
	targets         []store.GuardrailTarget
}

// fakeSource is an in-memory Source that counts calls, can fail them, and can
// run a hook before each read so tests gate a build without sleeping.
type fakeSource struct {
	mu      sync.Mutex
	data    fakeData
	calls   map[string]int
	errs    map[string]error // method name -> error
	failAll error
	// onCall runs before every Reader call, outside the lock. It may block; it
	// should return when ctx is done.
	onCall  func(ctx context.Context, method string)
	changes chan struct{}
}

func newFakeSource(d fakeData) *fakeSource {
	return &fakeSource{data: d, calls: map[string]int{}, errs: map[string]error{}, changes: make(chan struct{}, 1)}
}

// enter records the call and returns the error to inject, if any.
func (f *fakeSource) enter(ctx context.Context, method string) error {
	f.mu.Lock()
	f.calls[method]++
	hook := f.onCall
	err := f.errs[method]
	if err == nil {
		err = f.failAll
	}
	f.mu.Unlock()
	if hook != nil {
		hook(ctx, method)
	}
	return err
}

func (f *fakeSource) callCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// update mutates the data under the lock. It does not signal.
func (f *fakeSource) update(fn func(*fakeData)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.data)
}

func (f *fakeSource) setHook(fn func(ctx context.Context, method string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onCall = fn
}

func (f *fakeSource) setFailAll(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failAll = err
}

func (f *fakeSource) setErr(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.errs, method)
		return
	}
	f.errs[method] = err
}

// signal does a non-blocking send, like the real notifier.
func (f *fakeSource) signal() {
	select {
	case f.changes <- struct{}{}:
	default:
	}
}

func (f *fakeSource) closeChanges() { close(f.changes) }

// read returns a copy of a slice selected under the lock, so a later update
// never aliases a snapshot already built.
func read[T any](f *fakeSource, pick func(*fakeData) []T) []T {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(pick(&f.data))
}

func (f *fakeSource) ListProviderLimits(ctx context.Context) ([]store.ProviderLimit, error) {
	if err := f.enter(ctx, "ListProviderLimits"); err != nil {
		return nil, err
	}
	return nil, nil
}

func (f *fakeSource) Changes(ctx context.Context) <-chan struct{} {
	f.mu.Lock()
	f.calls["Changes"]++
	f.mu.Unlock()
	return f.changes
}

func (f *fakeSource) ListOrgs(ctx context.Context) ([]store.Org, error) {
	if err := f.enter(ctx, "ListOrgs"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.Org { return d.orgs }), nil
}

func (f *fakeSource) ListTeams(ctx context.Context, orgID string) ([]store.Team, error) {
	if err := f.enter(ctx, "ListTeams"); err != nil {
		return nil, err
	}
	return filterOrg(read(f, func(d *fakeData) []store.Team { return d.teams }), orgID, func(t store.Team) string { return t.OrgID }), nil
}

func (f *fakeSource) TrafficBlocks(context.Context) (store.TrafficBlocks, error) {
	return store.TrafficBlocks{}, nil
}

func (f *fakeSource) ListKeySources(context.Context) (map[string][]string, error) { return nil, nil }

func (f *fakeSource) ListVirtualKeys(ctx context.Context, orgID string) ([]store.VirtualKey, error) {
	if err := f.enter(ctx, "ListVirtualKeys"); err != nil {
		return nil, err
	}
	return filterOrg(read(f, func(d *fakeData) []store.VirtualKey { return d.keys }), orgID, func(k store.VirtualKey) string { return k.OrgID }), nil
}

func (f *fakeSource) ListProviders(ctx context.Context, orgID string) ([]store.Provider, error) {
	if err := f.enter(ctx, "ListProviders"); err != nil {
		return nil, err
	}
	return filterOrg(read(f, func(d *fakeData) []store.Provider { return d.providers }), orgID, func(p store.Provider) string { return p.OrgID }), nil
}

func (f *fakeSource) ListAllCredentials(ctx context.Context) ([]store.ProviderCredential, error) {
	if err := f.enter(ctx, "ListAllCredentials"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.ProviderCredential { return d.creds }), nil
}

func (f *fakeSource) ListAllModels(ctx context.Context) ([]store.Model, error) {
	if err := f.enter(ctx, "ListAllModels"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.Model { return d.models }), nil
}

func (f *fakeSource) ListAliases(ctx context.Context, orgID string) ([]store.Alias, error) {
	if err := f.enter(ctx, "ListAliases"); err != nil {
		return nil, err
	}
	return filterOrg(read(f, func(d *fakeData) []store.Alias { return d.aliases }), orgID, func(a store.Alias) string { return a.OrgID }), nil
}

func (f *fakeSource) ListConfigs(ctx context.Context, orgID string) ([]store.Config, error) {
	if err := f.enter(ctx, "ListConfigs"); err != nil {
		return nil, err
	}
	return filterOrg(read(f, func(d *fakeData) []store.Config { return d.configs }), orgID, func(c store.Config) string { return c.OrgID }), nil
}

func (f *fakeSource) ListServiceAccounts(ctx context.Context, orgID string) ([]store.ServiceAccount, error) {
	if err := f.enter(ctx, "ListServiceAccounts"); err != nil {
		return nil, err
	}
	return filterOrg(read(f, func(d *fakeData) []store.ServiceAccount { return d.serviceAccounts }), orgID, func(s store.ServiceAccount) string { return s.OrgID }), nil
}

func (f *fakeSource) ListPolicies(ctx context.Context) ([]store.Policy, error) {
	if err := f.enter(ctx, "ListPolicies"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.Policy { return d.policies }), nil
}

func (f *fakeSource) ListBudgets(ctx context.Context) ([]store.Budget, error) {
	if err := f.enter(ctx, "ListBudgets"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.Budget { return d.budgets }), nil
}

func (f *fakeSource) ListSharedBudgets(ctx context.Context, orgID string) ([]store.SharedBudget, error) {
	if err := f.enter(ctx, "ListSharedBudgets"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.SharedBudget {
		return filterOrg(d.shared, orgID, func(b store.SharedBudget) string { return b.OrgID })
	}), nil
}

func (f *fakeSource) ListSharedBudgetAttachments(ctx context.Context) ([]store.SharedBudgetAttachment, error) {
	if err := f.enter(ctx, "ListSharedBudgetAttachments"); err != nil {
		return nil, err
	}
	return read(f, func(d *fakeData) []store.SharedBudgetAttachment { return d.attached }), nil
}

func (f *fakeSource) ListMCPServers(ctx context.Context) ([]store.MCPServer, error) {
	return nil, f.enter(ctx, "ListMCPServers")
}

func (f *fakeSource) ListMCPGrants(ctx context.Context) ([]store.MCPGrant, error) {
	return nil, f.enter(ctx, "ListMCPGrants")
}

func (f *fakeSource) ListGuardrails(ctx context.Context) ([]store.Guardrail, error) {
	if err := f.enter(ctx, "ListGuardrails"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data.guardrails, nil
}

func (f *fakeSource) ListRequestTypeSettings(ctx context.Context) ([]store.RequestTypeSettings, error) {
	if err := f.enter(ctx, "ListRequestTypeSettings"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data.requestTypes, nil
}

func (f *fakeSource) ListGuardrailTargets(ctx context.Context) ([]store.GuardrailTarget, error) {
	if err := f.enter(ctx, "ListGuardrailTargets"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data.targets, nil
}

func filterOrg[T any](rows []T, orgID string, org func(T) string) []T {
	var out []T
	for _, r := range rows {
		if org(r) == orgID {
			out = append(out, r)
		}
	}
	return out
}

// readerMethods lists every Reader method name, for table tests.
var readerMethods = []string{
	"ListOrgs", "ListTeams", "ListVirtualKeys", "ListServiceAccounts", "ListProviders", "ListAllCredentials",
	"ListAllModels", "ListAliases", "ListConfigs", "ListPolicies", "ListBudgets",
	"ListSharedBudgets", "ListSharedBudgetAttachments",
}

// guardSource wraps a Source and counts every call, including Changes. After
// arm, the count at that moment is the baseline the hot-path test compares to.
type guardSource struct {
	Source
	mu    sync.Mutex
	calls int
	armed int
}

func (g *guardSource) count() { g.mu.Lock(); g.calls++; g.mu.Unlock() }

// arm records the current call count as the baseline and returns it.
func (g *guardSource) arm() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.armed = g.calls
	return g.armed
}

// Calls returns the total number of calls seen so far.
func (g *guardSource) Calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *guardSource) Changes(ctx context.Context) <-chan struct{} {
	g.count()
	return g.Source.Changes(ctx)
}

func (g *guardSource) ListOrgs(ctx context.Context) ([]store.Org, error) {
	g.count()
	return g.Source.ListOrgs(ctx)
}

func (g *guardSource) ListTeams(ctx context.Context, orgID string) ([]store.Team, error) {
	g.count()
	return g.Source.ListTeams(ctx, orgID)
}

func (g *guardSource) ListVirtualKeys(ctx context.Context, orgID string) ([]store.VirtualKey, error) {
	g.count()
	return g.Source.ListVirtualKeys(ctx, orgID)
}

func (g *guardSource) ListProviders(ctx context.Context, orgID string) ([]store.Provider, error) {
	g.count()
	return g.Source.ListProviders(ctx, orgID)
}

func (g *guardSource) ListAllCredentials(ctx context.Context) ([]store.ProviderCredential, error) {
	g.count()
	return g.Source.ListAllCredentials(ctx)
}

func (g *guardSource) ListAllModels(ctx context.Context) ([]store.Model, error) {
	g.count()
	return g.Source.ListAllModels(ctx)
}

func (g *guardSource) ListAliases(ctx context.Context, orgID string) ([]store.Alias, error) {
	g.count()
	return g.Source.ListAliases(ctx, orgID)
}

func (g *guardSource) ListConfigs(ctx context.Context, orgID string) ([]store.Config, error) {
	g.count()
	return g.Source.ListConfigs(ctx, orgID)
}

func (g *guardSource) ListPolicies(ctx context.Context) ([]store.Policy, error) {
	g.count()
	return g.Source.ListPolicies(ctx)
}

func (g *guardSource) ListBudgets(ctx context.Context) ([]store.Budget, error) {
	g.count()
	return g.Source.ListBudgets(ctx)
}

func (g *guardSource) ListSharedBudgets(ctx context.Context, orgID string) ([]store.SharedBudget, error) {
	g.count()
	return g.Source.ListSharedBudgets(ctx, orgID)
}

func (g *guardSource) ListSharedBudgetAttachments(ctx context.Context) ([]store.SharedBudgetAttachment, error) {
	g.count()
	return g.Source.ListSharedBudgetAttachments(ctx)
}

// fakeDecrypter records the ciphertexts it is asked to open and returns a
// plaintext derived from them. Ciphertexts in fail are rejected with err.
type fakeDecrypter struct {
	mu     sync.Mutex
	opened []string
	fail   map[string]error
}

func (d *fakeDecrypter) Decrypt(ciphertext string, aad []byte) (secrets.Secret, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opened = append(d.opened, ciphertext)
	if err := d.fail[ciphertext]; err != nil {
		return secrets.Secret{}, err
	}
	return secrets.NewSecret("plain-of-" + ciphertext), nil
}

var errBoom = errors.New("boom")

// waitFor receives from ch or fails the test after a generous guard timeout.
// The timeout only bounds a hung test; it is never a synchronisation delay.
func waitFor[T any](t interface {
	Helper()
	Fatalf(string, ...any)
}, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}
