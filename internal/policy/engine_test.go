package policy

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// fixture is a real SQLite store with one org, two teams, three keys and the
// alias team-default pointing at a two-target fallback config.
type fixture struct {
	st *sqlite.Store

	orgID, teamID, otherTeamID string
	// Key IDs and their hashes (the snapshot index).
	teamKeyID, noTeamKeyID, otherTeamKeyID    string
	teamKeyHash, noTeamKeyHash, otherTeamHash string
	version                                   uint64
}

const aliasConfigBody = `{"strategy":{"mode":"fallback"},"targets":[{"model":"azure-eastus/gpt-5"},{"model":"openai/gpt-5"}]}`

func newFixture(t testing.TB) *fixture {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	f := &fixture{st: st}
	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	must(err)
	team, err := st.CreateTeam(ctx, store.Team{OrgID: org.ID, Slug: "core", Name: "Core"})
	must(err)
	other, err := st.CreateTeam(ctx, store.Team{OrgID: org.ID, Slug: "other", Name: "Other"})
	must(err)
	f.orgID, f.teamID, f.otherTeamID = org.ID, team.ID, other.ID

	cfg, err := st.CreateConfig(ctx, store.Config{OrgID: org.ID, Name: "team-default-cfg", Body: json.RawMessage(aliasConfigBody)})
	must(err)
	_, err = st.CreateAlias(ctx, store.Alias{OrgID: org.ID, Name: "team-default", ConfigID: cfg.ID})
	must(err)

	mk := func(name string, teamID *string) (id, hash string) {
		gk, err := secrets.GenerateKey()
		must(err)
		vk, err := st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: name, KeyHash: gk.Hash, KeyPrefix: gk.Prefix, TeamID: teamID})
		must(err)
		return vk.ID, gk.Hash
	}
	f.teamKeyID, f.teamKeyHash = mk("team-key", &team.ID)
	f.noTeamKeyID, f.noTeamKeyHash = mk("no-team-key", nil)
	f.otherTeamKeyID, f.otherTeamHash = mk("other-team-key", &other.ID)
	return f
}

func (f *fixture) setPolicy(t *testing.T, scope store.ScopeType, id, body string) {
	t.Helper()
	if _, err := f.st.UpsertPolicy(t.Context(), scope, id, json.RawMessage(body)); err != nil {
		t.Fatalf("UpsertPolicy(%s, %s): %v", scope, id, err)
	}
}

func (f *fixture) build(t testing.TB) *snapshot.Snapshot {
	t.Helper()
	f.version++
	s, err := snapshot.Build(context.Background(), f.st, nil, f.version, time.Now())
	if err != nil {
		t.Fatalf("snapshot.Build: %v", err)
	}
	return s
}

func key(t testing.TB, s *snapshot.Snapshot, hash string) *snapshot.Key {
	t.Helper()
	k, ok := s.Key(hash)
	if !ok {
		t.Fatal("key not in snapshot")
	}
	return k
}

// leafTargets flattens targets[].model of a routing config body, recursing into
// nested configs. WI-16 owns the real config parser; this is test-only.
func leafTargets(body json.RawMessage) []string {
	var cfg struct {
		Model   string            `json:"model"`
		Targets []json.RawMessage `json:"targets"`
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		return nil
	}
	if len(cfg.Targets) == 0 {
		if cfg.Model == "" {
			return nil
		}
		return []string{cfg.Model}
	}
	var out []string
	for _, tgt := range cfg.Targets {
		out = append(out, leafTargets(tgt)...)
	}
	return out
}

// aliasTargets resolves alias name to its leaf targets using only the snapshot.
func aliasTargets(t *testing.T, s *snapshot.Snapshot, orgID, name string) []string {
	t.Helper()
	a, ok := s.Alias(orgID, name)
	if !ok {
		t.Fatalf("alias %q not in snapshot", name)
	}
	c, ok := s.Config(a.ConfigID)
	if !ok {
		t.Fatalf("config %q not in snapshot", a.ConfigID)
	}
	return leafTargets(c.Body)
}

func TestLeafTargetsFlattensNestedConfigs(t *testing.T) {
	body := json.RawMessage(`{"targets":[{"model":"a/1"},{"targets":[{"model":"b/2"},{"targets":[{"model":"c/3"}]}]}]}`)
	if got, want := leafTargets(body), []string{"a/1", "b/2", "c/3"}; !slices.Equal(got, want) {
		t.Errorf("leafTargets = %v, want %v", got, want)
	}
}

func TestEngineResolveMergesOrgTeamKey(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeOrg, f.orgID, `{"allow":["org/*"],"deny":["org/bad"],"required_metadata":["env"]}`)
	f.setPolicy(t, store.ScopeTeam, f.teamID, `{"allow":["team/*"],"deny":["team/bad"],"required_metadata":["feature"]}`)
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"deny":["key/bad"],"required_metadata":["user_id"]}`)
	s := f.build(t)

	e, err := NewEngine().Resolve(s, key(t, s, f.teamKeyHash))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.AllowLists(); len(got) != 2 || got[0].Scope != store.ScopeOrg || got[1].Scope != store.ScopeTeam {
		t.Errorf("AllowLists = %v, want the org's and the team's (the key is silent)", got)
	}
	if got, want := e.Deny(), []string{"key/bad", "org/bad", "team/bad"}; !slices.Equal(got, want) {
		t.Errorf("Deny = %v, want %v", got, want)
	}
	if got, want := e.RequiredMetadata(), []string{"env", "feature", "user_id"}; !slices.Equal(got, want) {
		t.Errorf("RequiredMetadata = %v, want %v", got, want)
	}
}

func TestEngineSkipsMissingScopes(t *testing.T) {
	f := newFixture(t)
	// Only the org has a row. The team key's team has none, the no-team key has
	// no team at all, and no key has its own row.
	f.setPolicy(t, store.ScopeOrg, f.orgID, `{"deny":["x/*"]}`)
	s := f.build(t)
	eng := NewEngine()
	for name, hash := range map[string]string{"team without row": f.teamKeyHash, "no team": f.noTeamKeyHash} {
		t.Run(name, func(t *testing.T) {
			e, err := eng.Resolve(s, key(t, s, hash))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(e.Deny(), []string{"x/*"}) || e.Restricted() {
				t.Errorf("effective = deny %v restricted %v", e.Deny(), e.Restricted())
			}
		})
	}
}

func TestEngineTeamPolicyDoesNotLeakToOtherTeam(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeTeam, f.teamID, `{"allow":["team/*"],"required_metadata":["feature"]}`)
	s := f.build(t)
	eng := NewEngine()

	mine, err := eng.Resolve(s, key(t, s, f.teamKeyHash))
	if err != nil || !mine.Restricted() {
		t.Fatalf("own team: %v restricted=%v", err, mine != nil && mine.Restricted())
	}
	for name, hash := range map[string]string{"other team": f.otherTeamHash, "no team": f.noTeamKeyHash} {
		e, err := eng.Resolve(s, key(t, s, hash))
		if err != nil {
			t.Fatal(err)
		}
		if e.Restricted() || len(e.RequiredMetadata()) != 0 {
			t.Errorf("%s inherited the team policy: restricted=%v required=%v", name, e.Restricted(), e.RequiredMetadata())
		}
	}
}

func TestEngineNoPoliciesIsOpen(t *testing.T) {
	f := newFixture(t)
	s := f.build(t)
	e, err := NewEngine().Resolve(s, key(t, s, f.teamKeyHash))
	if err != nil {
		t.Fatal(err)
	}
	if e.Restricted() || len(e.Deny()) != 0 || len(e.RequiredMetadata()) != 0 {
		t.Errorf("want the open policy, got allow=%v deny=%v required=%v", e.AllowLists(), e.Deny(), e.RequiredMetadata())
	}
}

func TestEngineInvalidBodyFailsClosed(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeTeam, f.teamID, `{"deny":["SENTINEL-BODY-TEXT",1]}`)
	s := f.build(t)
	eng := NewEngine()
	k := key(t, s, f.teamKeyHash)

	e, err := eng.Resolve(s, k)
	if e != nil || !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("Resolve = %v, %v; want nil, ErrInvalidPolicy", e, err)
	}
	if !strings.Contains(err.Error(), "team") || !strings.Contains(err.Error(), f.teamID) {
		t.Errorf("error %q does not name the scope and id", err)
	}
	if strings.Contains(err.Error(), "SENTINEL-BODY-TEXT") {
		t.Errorf("error %q echoes the body", err)
	}

	parses := eng.cur.Load().parses.Load()
	if _, err2 := eng.Resolve(s, k); !errors.Is(err2, ErrInvalidPolicy) {
		t.Errorf("second Resolve = %v, want the cached failure", err2)
	}
	if got := eng.cur.Load().parses.Load(); got != parses {
		t.Errorf("parses went from %d to %d; the failure must be cached", parses, got)
	}

	// Keys outside the broken team are unaffected.
	if _, err := eng.Resolve(s, key(t, s, f.otherTeamHash)); err != nil {
		t.Errorf("other team's key: %v", err)
	}
	if _, err := eng.Resolve(s, key(t, s, f.noTeamKeyHash)); err != nil {
		t.Errorf("no-team key: %v", err)
	}
}

// TestAliasEndToEndFromSnapshot drives the D5 cases through Resolve and the
// snapshot's own Alias and Config rows.
func TestAliasEndToEndFromSnapshot(t *testing.T) {
	tests := []struct {
		name          string
		keyPolicy     string
		wantRequested error
		wantKept      []string
		wantDenied    []string
		wantFilterErr error
		wantListable  bool
	}{
		{
			name:          "allow the alias only",
			keyPolicy:     `{"allow":["team-default"]}`,
			wantRequested: nil,
			wantKept:      []string{"azure-eastus/gpt-5", "openai/gpt-5"},
			wantListable:  true,
		},
		{
			name:          "deny one target",
			keyPolicy:     `{"allow":["team-default"],"deny":["openai/*"]}`,
			wantRequested: nil,
			wantKept:      []string{"azure-eastus/gpt-5"},
			wantDenied:    []string{"openai/gpt-5"},
			wantListable:  true,
		},
		{
			name:          "deny all targets",
			keyPolicy:     `{"allow":["team-default"],"deny":["openai/*","azure-eastus/*"]}`,
			wantRequested: nil,
			wantDenied:    []string{"azure-eastus/gpt-5", "openai/gpt-5"},
			wantFilterErr: ErrModelDenied,
			wantListable:  false,
		},
		{
			name:          "alias not allowed when only its targets are listed",
			keyPolicy:     `{"allow":["azure-eastus/gpt-5","openai/gpt-5"]}`,
			wantRequested: ErrModelNotAllowed,
			wantKept:      []string{"azure-eastus/gpt-5", "openai/gpt-5"},
			wantListable:  false,
		},
		{
			name:          "deny names the alias itself",
			keyPolicy:     `{"deny":["team-default"]}`,
			wantRequested: ErrModelDenied,
			wantKept:      []string{"azure-eastus/gpt-5", "openai/gpt-5"},
			wantListable:  false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.setPolicy(t, store.ScopeKey, f.teamKeyID, tc.keyPolicy)
			s := f.build(t)
			k := key(t, s, f.teamKeyHash)
			e, err := NewEngine().Resolve(s, k)
			if err != nil {
				t.Fatal(err)
			}
			targets := aliasTargets(t, s, k.OrgID, "team-default")
			if want := []string{"azure-eastus/gpt-5", "openai/gpt-5"}; !slices.Equal(targets, want) {
				t.Fatalf("alias targets from snapshot = %v, want %v", targets, want)
			}

			if got := e.CheckRequested("team-default"); !errors.Is(got, tc.wantRequested) {
				t.Errorf("CheckRequested(team-default) = %v, want %v", got, tc.wantRequested)
			}
			kept, denied, err := e.FilterTargets(targets)
			if !errors.Is(err, tc.wantFilterErr) {
				t.Errorf("FilterTargets error = %v, want %v", err, tc.wantFilterErr)
			}
			if !slices.Equal(kept, tc.wantKept) {
				t.Errorf("kept = %v, want %v", kept, tc.wantKept)
			}
			if !slices.Equal(denied, tc.wantDenied) {
				t.Errorf("denied = %v, want %v", denied, tc.wantDenied)
			}
			if got := e.Listable("team-default", targets); got != tc.wantListable {
				t.Errorf("Listable = %v, want %v", got, tc.wantListable)
			}
		})
	}
}

func TestEngineCachesPerSnapshot(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"allow":["a/*"]}`)
	s1 := f.build(t)
	eng := NewEngine()

	a, err := eng.Resolve(s1, key(t, s1, f.teamKeyHash))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := eng.Resolve(s1, key(t, s1, f.teamKeyHash))
	if a != b {
		t.Error("the same key and snapshot must return the same *Effective")
	}

	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"allow":["b/*"]}`)
	s2 := f.build(t)
	c, err := eng.Resolve(s2, key(t, s2, f.teamKeyHash))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.AllowLists()[0].Patterns, []string{"b/*"}) {
		t.Errorf("Allow after rebuild = %v, want [b/*]", c.AllowLists())
	}
	if eng.cur.Load().snap != s2 {
		t.Error("cache did not move to the newer snapshot")
	}
}

func TestEngineOlderSnapshotDoesNotRewindCache(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"allow":["old/*"]}`)
	older := f.build(t)
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"allow":["new/*"]}`)
	newer := f.build(t)
	eng := NewEngine()

	if _, err := eng.Resolve(newer, key(t, newer, f.teamKeyHash)); err != nil {
		t.Fatal(err)
	}
	e, err := eng.Resolve(older, key(t, older, f.teamKeyHash))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.AllowLists()[0].Patterns, []string{"old/*"}) {
		t.Errorf("older snapshot resolved to %v, want its own data [old/*]", e.AllowLists())
	}
	if eng.cur.Load().snap != newer {
		t.Error("an older snapshot moved the cache backwards")
	}
	e2, _ := eng.Resolve(newer, key(t, newer, f.teamKeyHash))
	if !slices.Equal(e2.AllowLists()[0].Patterns, []string{"new/*"}) {
		t.Errorf("newer snapshot resolved to %v, want [new/*]", e2.AllowLists())
	}
}

func TestEngineConcurrentResolve(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeOrg, f.orgID, `{"deny":["x/*"]}`)
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"allow":["a/*"]}`)
	snaps := []*snapshot.Snapshot{f.build(t), f.build(t), f.build(t)}
	hashes := []string{f.teamKeyHash, f.noTeamKeyHash, f.otherTeamHash}
	eng := NewEngine()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() { // keeps moving the cache between snapshots
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				s := snaps[i%len(snaps)]
				_, _ = eng.Resolve(s, key(t, s, f.teamKeyHash))
			}
		}
	})
	var workers sync.WaitGroup
	for g := range 32 {
		workers.Go(func() {
			for i := range 200 {
				s := snaps[(g+i)%len(snaps)]
				k := key(t, s, hashes[(g+i)%len(hashes)])
				e, err := eng.Resolve(s, k)
				if err != nil {
					t.Errorf("Resolve: %v", err)
					return
				}
				if !slices.Equal(e.Deny(), []string{"x/*"}) {
					t.Errorf("Deny = %v, want [x/*]: result incomplete", e.Deny())
					return
				}
				if k.ID == f.teamKeyID && !e.Restricted() {
					t.Error("team key lost its allow list")
					return
				}
			}
		})
	}
	workers.Wait()
	close(stop)
	wg.Wait()
}

func BenchmarkResolveCached(b *testing.B) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(b.TempDir(), "gw.db")})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	org, _ := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	gk, _ := secrets.GenerateKey()
	vk, err := st.CreateVirtualKey(ctx, store.VirtualKey{OrgID: org.ID, Name: "k", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := st.UpsertPolicy(ctx, store.ScopeKey, vk.ID, json.RawMessage(`{"allow":["a/*"],"deny":["b/*"]}`)); err != nil {
		b.Fatal(err)
	}
	s, err := snapshot.Build(ctx, st, nil, 1, time.Now())
	if err != nil {
		b.Fatal(err)
	}
	k, _ := s.Key(gk.Hash)
	eng := NewEngine()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := eng.Resolve(s, k); err != nil {
			b.Fatal(err)
		}
	}
}

// ResolveUncached keeps nothing, so keys built per request cannot grow the
// cache.
func TestResolveUncachedDoesNotCache(t *testing.T) {
	e := NewEngine()
	snap := snapshot.NewHolder().Current()
	for range 100 {
		if _, err := e.ResolveUncached(snap, &snapshot.Key{ID: "playground:u", OrgID: "org"}); err != nil {
			t.Fatal(err)
		}
	}
	if c := e.cur.Load(); c != nil {
		t.Errorf("cache was created: %v", c)
	}
}

func TestEngineCompleteness(t *testing.T) {
	const full = `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`
	tests := []struct {
		name, key string // "" = no key policy
		budget    store.ScopeType
		want      bool
	}{
		{"no policy", "", "", false},
		{"all stated", full, "", true},
		{"no allow", `{"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`, "", false},
		{"no rpm", `{"allow":["*"],"rate_limits":{"tpm":0},"unlimited_budget":true}`, "", false},
		{"no tpm", `{"allow":["*"],"rate_limits":{"rpm":0},"unlimited_budget":true}`, "", false},
		{"no budget statement", `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0}}`, "", false},
		{"unlimited false", `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":false}`, "", false},
		{"key budget", `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0}}`, store.ScopeKey, true},
		{"team budget is not the key's", `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0}}`, store.ScopeTeam, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			// Wider scopes never complete a key.
			f.setPolicy(t, store.ScopeOrg, f.orgID, full)
			f.setPolicy(t, store.ScopeTeam, f.teamID, full)
			if tc.key != "" {
				f.setPolicy(t, store.ScopeKey, f.teamKeyID, tc.key)
			}
			if tc.budget != "" {
				id := f.teamKeyID
				if tc.budget == store.ScopeTeam {
					id = f.teamID
				}
				f.setBudget(t, tc.budget, id, store.PeriodMonthly, 100, 0, time.Time{})
			}
			s := f.build(t)
			e, err := NewEngine().Resolve(s, key(t, s, f.teamKeyHash))
			if err != nil {
				t.Fatal(err)
			}
			if e.Complete() != tc.want {
				t.Errorf("Complete = %v, want %v", e.Complete(), tc.want)
			}
		})
	}
}
