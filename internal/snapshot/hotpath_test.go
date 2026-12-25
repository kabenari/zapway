package snapshot

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
)

// hotFixture is a real SQLite store holding every entity kind a request reads.
type hotFixture struct {
	st    *sqlite.Store
	token string // the plaintext virtual key a client would send
	dec   *secrets.Cipher

	orgID, teamID, keyID, cfgID string
	openaiPlain                 string
}

const hotLlamaSlug = "huggingface/meta-llama/Llama-3.1-8B"

func newHotFixture(t *testing.T) *hotFixture {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() }) // idempotent: the test closes it earlier

	f := &hotFixture{st: st, dec: testCipher(t), openaiPlain: "sk-test-not-a-real-key"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	org, err := st.CreateOrg(ctx, store.Org{Slug: "acme", Name: "Acme"})
	must(err)
	team, err := st.CreateTeam(ctx, store.Team{OrgID: org.ID, Slug: "core", Name: "Core"})
	must(err)
	user, err := st.CreateUser(ctx, store.User{OrgID: org.ID, Email: "dev@example.test", Name: "Dev", Role: store.RoleAdmin, AuthSource: "local"})
	must(err)

	cfg, err := st.CreateConfig(ctx, store.Config{OrgID: org.ID, Name: "default", Body: json.RawMessage(`{"strategy":"single"}`)})
	must(err)
	_, err = st.CreateAlias(ctx, store.Alias{OrgID: org.ID, Name: "fast", ConfigID: cfg.ID})
	must(err)

	gk, err := secrets.GenerateKey()
	must(err)
	vk, err := st.CreateVirtualKey(ctx, store.VirtualKey{
		OrgID: org.ID, Name: "ci", KeyHash: gk.Hash, KeyPrefix: gk.Prefix,
		UserID: &user.ID, TeamID: &team.ID, ConfigID: &cfg.ID, Metadata: json.RawMessage(`{"env":"test"}`),
	})
	must(err)

	// An Ollama-style provider without credentials.
	ollama, err := st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: "ollama", Type: "ollama", Name: "Ollama", BaseURL: "http://127.0.0.1:11434", Enabled: true})
	must(err)
	_, err = st.CreateModel(ctx, store.Model{ProviderID: ollama.ID, Name: "llama3", UpstreamID: "llama3", Enabled: true})
	must(err)

	// An OpenAI-style provider with one encrypted credential.
	openai, err := st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: "openai", Type: "openai", Name: "OpenAI", BaseURL: "https://api.example.test", Enabled: true})
	must(err)
	_, err = st.CreateModel(ctx, store.Model{ProviderID: openai.ID, Name: "gpt-5", UpstreamID: "gpt-5", Enabled: true})
	must(err)
	credID := store.NewID(store.PrefixCredential)
	ct, err := f.dec.Encrypt(secrets.NewSecret(f.openaiPlain), secrets.CredentialAAD(credID))
	must(err)
	_, err = st.CreateCredential(ctx, store.ProviderCredential{ID: credID, ProviderID: openai.ID, Label: "primary", Ciphertext: ct, KeyVersion: f.dec.KeyVersion(), Weight: 1, Enabled: true})
	must(err)

	// A provider whose model slug contains a second "/".
	hf, err := st.CreateProvider(ctx, store.Provider{OrgID: org.ID, Slug: "huggingface", Type: "huggingface", Name: "HF", Enabled: true})
	must(err)
	_, err = st.CreateModel(ctx, store.Model{ProviderID: hf.ID, Name: "meta-llama/Llama-3.1-8B", UpstreamID: "meta-llama/Llama-3.1-8B", Enabled: true})
	must(err)

	for _, p := range []struct {
		scope store.ScopeType
		id    string
	}{{store.ScopeOrg, org.ID}, {store.ScopeTeam, team.ID}, {store.ScopeKey, vk.ID}} {
		_, err = st.UpsertPolicy(ctx, p.scope, p.id, json.RawMessage(`{"allow":["*"]}`))
		must(err)
		_, err = st.UpsertBudget(ctx, store.Budget{ScopeType: p.scope, ScopeID: p.id, Period: store.PeriodMonthly, LimitNanoUSD: 5_000_000_000})
		must(err)
	}

	f.token = gk.Plaintext.Reveal()
	f.orgID, f.teamID, f.keyID, f.cfgID = org.ID, team.ID, vk.ID, cfg.ID
	return f
}

// request does every read a request handler makes and reports each failure.
// It returns false after the first failure so a broken run stays readable.
func (f *hotFixture) request(h *Holder, report func(string, ...any)) bool {
	s := h.Current()
	k, ok := s.Key(secrets.HashKey(f.token))
	if !ok || k.ID != f.keyID {
		report("Key: ok=%v key=%+v", ok, k)
		return false
	}
	team, ok := s.Team(k.TeamID)
	if !ok || team.ID != f.teamID {
		report("Team: ok=%v", ok)
		return false
	}
	if org, ok := s.Org(k.OrgID); !ok || org.ID != f.orgID {
		report("Org: ok=%v", ok)
		return false
	}
	for _, sc := range []struct {
		scope store.ScopeType
		id    string
	}{{store.ScopeKey, k.ID}, {store.ScopeTeam, team.ID}, {store.ScopeOrg, k.OrgID}} {
		if _, ok := s.Policy(sc.scope, sc.id); !ok {
			report("Policy %s: not found", sc.scope)
			return false
		}
		if b := s.Budgets(sc.scope, sc.id); len(b) != 1 || b[0].LimitNanoUSD != 5_000_000_000 {
			report("Budgets %s: %+v", sc.scope, b)
			return false
		}
	}
	if c, ok := s.Config(k.ConfigID); !ok || c.ID != f.cfgID {
		report("Config: ok=%v", ok)
		return false
	}
	if a, ok := s.Alias(k.OrgID, "fast"); !ok || a.ConfigID != f.cfgID {
		report("Alias: ok=%v", ok)
		return false
	}
	if m, p, ok := s.Model(k.OrgID, hotLlamaSlug); !ok || m.Name != "meta-llama/Llama-3.1-8B" || p.Slug != "huggingface" {
		report("Model %s: ok=%v", hotLlamaSlug, ok)
		return false
	}
	if _, p, ok := s.Model(k.OrgID, "ollama/llama3"); !ok || len(p.Credentials) != 0 {
		report("Model ollama/llama3: ok=%v", ok)
		return false
	}
	m, p, ok := s.Model(k.OrgID, "openai/gpt-5")
	if !ok || m.UpstreamID != "gpt-5" || len(p.Credentials) != 1 || p.Credentials[0].Secret.Reveal() != f.openaiPlain {
		report("Model openai/gpt-5 or its credential: ok=%v", ok)
		return false
	}
	if pp, ok := s.Provider(k.OrgID, "openai"); !ok || pp != p {
		report("Provider(openai): ok=%v", ok)
		return false
	}
	return true
}

// TestHotPathMakesNoDBCall is the proof of WI-4's "done when": once the
// snapshot is built, every read a request makes works with the database closed
// and never reaches the Source. The call-counting guard and the closed
// database back each other up.
func TestHotPathMakesNoDBCall(t *testing.T) {
	f := newHotFixture(t)
	guard := &guardSource{Source: f.st}
	mgr := NewManager(guard, f.dec, Options{})
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if guard.Calls() == 0 {
		t.Fatal("building the snapshot made no store call; the guard is not wired in")
	}
	mgr.Stop()

	calls0 := guard.arm()
	if err := f.st.Close(); err != nil {
		t.Fatalf("closing store: %v", err)
	}
	if err := f.st.Ping(t.Context()); err == nil {
		t.Fatal("store still answers after Close; the closed-database leg proves nothing")
	}

	const goroutines, iterations = 32, 200
	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			for range iterations {
				if !f.request(mgr.Holder(), t.Errorf) {
					return
				}
			}
		})
	}
	wg.Wait()

	if got := guard.Calls(); got != calls0 {
		t.Errorf("store calls during requests = %d, want 0", got-calls0)
	}
}

// TestHotPathGuardIsNotVacuous shows the proof above can fail: with the guard
// armed and the store closed, a direct read is counted and errors.
func TestHotPathGuardIsNotVacuous(t *testing.T) {
	f := newHotFixture(t)
	guard := &guardSource{Source: f.st}
	calls0 := guard.arm()
	if err := f.st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ListOrgs(t.Context()); err == nil {
		t.Error("ListOrgs on a closed store succeeded")
	}
	if got := guard.Calls(); got != calls0+1 {
		t.Errorf("guard counted %d calls, want 1", got-calls0)
	}
}

// TestHotPathNotBlockedBySlowRebuild shows a rebuild stuck inside the source
// does not stall readers, which keep seeing the previous snapshot.
func TestHotPathNotBlockedBySlowRebuild(t *testing.T) {
	src := newFakeSource(baseData())
	onPub, pubs := publishRecorder()
	mgr := NewManager(src, nil, Options{OnPublish: onPub})
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)
	v1 := (<-pubs)

	inBuild := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	src.setHook(func(ctx context.Context, method string) {
		if method != "ListOrgs" {
			return
		}
		once.Do(func() {
			close(inBuild)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	})
	src.update(func(d *fakeData) {
		d.keys = append(d.keys, store.VirtualKey{ID: "key_new", OrgID: "org_1", KeyHash: "hashnew", KeyPrefix: "gw-dddddd"})
	})
	src.signal()
	<-inBuild // the rebuild is now hanging inside the source

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			s := mgr.Holder().Current()
			if s != v1 {
				t.Error("reader saw a snapshot other than the previous one while the rebuild hung")
				return
			}
			if _, ok := s.Key("hash1"); !ok {
				t.Error("old key missing during slow rebuild")
				return
			}
			if _, _, ok := s.Model("org_1", "openai/gpt-5"); !ok {
				t.Error("model lookup failed during slow rebuild")
				return
			}
		}
	}()
	waitFor(t, done, "readers while the rebuild hangs")

	close(release)
	v2 := waitFor(t, pubs, "version 2")
	if v2.Version() != 2 {
		t.Fatalf("Version() = %d, want 2", v2.Version())
	}
	if _, ok := v2.Key("hashnew"); !ok {
		t.Error("new key missing after release")
	}
}

// TestHotPathNotBlockedByDownStore shows that when every store call fails,
// lookups keep returning the last good data while failed rebuilds pile up.
func TestHotPathNotBlockedByDownStore(t *testing.T) {
	src := newFakeSource(baseData())
	clk := newFakeClock()
	onPub, pubs := publishRecorder()
	mgr := NewManager(src, nil, Options{After: clk.After, OnPublish: onPub})
	if err := mgr.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)
	v1 := (<-pubs)

	src.setFailAll(errBoom)
	src.signal()
	for attempt := 1; attempt <= 3; attempt++ {
		waitFor(t, clk.asked, "retry wait")
		if got := mgr.Status().Failures; got != attempt {
			t.Errorf("Failures = %d, want %d", got, attempt)
		}
		s := mgr.Holder().Current()
		if s != v1 {
			t.Fatalf("snapshot changed while the store is down (attempt %d)", attempt)
		}
		if _, ok := s.Key("hash1"); !ok {
			t.Error("key lookup failed while the store is down")
		}
		if _, _, ok := s.Model("org_1", hotLlamaSlug); !ok {
			t.Error("model lookup failed while the store is down")
		}
		clk.fire <- time.Time{}
	}
}
