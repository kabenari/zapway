package policy

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

// TestHotPathPolicyNoDBCall proves policy resolution and every check work with
// the database closed: they read only the snapshot. The package imports no
// store implementation outside tests, so the invariant also holds by
// construction.
func TestHotPathPolicyNoDBCall(t *testing.T) {
	f := newFixture(t)
	f.setPolicy(t, store.ScopeOrg, f.orgID, `{"deny":["huggingface/*"],"required_metadata":["env"]}`)
	f.setPolicy(t, store.ScopeKey, f.teamKeyID, `{"allow":["team-default","openai/*"],"deny":["openai/gpt-5-pro"]}`)
	s := f.build(t)
	k := key(t, s, f.teamKeyHash)
	targets := aliasTargets(t, s, k.OrgID, "team-default")
	snapshotStats := s.Stats()

	if err := f.st.Close(); err != nil {
		t.Fatalf("closing store: %v", err)
	}
	if err := f.st.Ping(t.Context()); err == nil {
		t.Fatal("store still answers after Close; the closed-database leg proves nothing")
	}

	eng := NewEngine()
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 200 {
				e, err := eng.Resolve(s, k)
				if err != nil {
					t.Errorf("Resolve: %v", err)
					return
				}
				if err := e.CheckRequested("team-default"); err != nil {
					t.Errorf("CheckRequested(team-default) = %v", err)
					return
				}
				if err := e.CheckRequested("openai/gpt-5-pro"); !errors.Is(err, ErrModelDenied) {
					t.Errorf("CheckRequested(openai/gpt-5-pro) = %v, want ErrModelDenied", err)
					return
				}
				if err := e.CheckRequested("azure/x"); !errors.Is(err, ErrModelNotAllowed) {
					t.Errorf("CheckRequested(azure/x) = %v, want ErrModelNotAllowed", err)
					return
				}
				kept, denied, err := e.FilterTargets(targets)
				if err != nil || len(kept) != 2 || len(denied) != 0 {
					t.Errorf("FilterTargets = %v, %v, %v", kept, denied, err)
					return
				}
				if !e.Listable("team-default", targets) || e.Listable("huggingface/meta-llama/Llama-3.1-8B", []string{"huggingface/meta-llama/Llama-3.1-8B"}) {
					t.Error("Listable gave the wrong answer")
					return
				}
				err = e.CheckMetadata(map[string]string{})
				var me *MissingMetadataError
				if !errors.As(err, &me) || !slices.Equal(me.Keys, []string{"env"}) {
					t.Errorf("CheckMetadata = %v, want missing env", err)
					return
				}
				if e.CheckMetadata(map[string]string{"env": "dev"}) != nil {
					t.Error("CheckMetadata with env set must pass")
					return
				}
			}
		})
	}
	wg.Wait()

	// The snapshot is immutable: nothing above changed what it holds.
	if got := s.Stats(); got != snapshotStats {
		t.Errorf("snapshot stats changed from %+v to %+v", snapshotStats, got)
	}
}
