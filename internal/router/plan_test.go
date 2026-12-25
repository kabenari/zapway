package router

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/snapshot"
)

func noTarget(t *testing.T, err error) *NoTargetError {
	t.Helper()
	var nt *NoTargetError
	if !errors.As(err, &nt) || !errors.Is(err, ErrNoTarget) {
		t.Fatalf("err = %v, want *NoTargetError", err)
	}
	return nt
}

func TestResolveOrderKeyConfigThenAliasThenSlug(t *testing.T) {
	w := newWorld(t)
	for _, s := range []string{"a/m1", "b/m2", "c/m3"} {
		w.model(w.orgA, s, true)
	}
	keyCfg := w.config(w.orgA, "key", `{"model":"a/m1"}`)
	w.alias(w.orgA, "team", w.config(w.orgA, "alias", `{"model":"b/m2"}`))
	snap := w.snap()
	r := New(Options{})

	p, err := r.Resolve(snap, w.key(w.orgA, keyCfg), "team", Input{})
	must(t, err)
	if p.Via() != ViaKey || p.Leaves()[0].Slug != "a/m1" || p.ConfigID() != keyCfg {
		t.Errorf("key config must win: via=%s leaves=%v", p.Via(), p.Leaves())
	}
	p, err = r.Resolve(snap, w.key(w.orgA, ""), "team", Input{})
	must(t, err)
	if p.Via() != ViaAlias || p.Leaves()[0].Slug != "b/m2" || p.Matched() != -1 {
		t.Errorf("alias: via=%s leaves=%v", p.Via(), p.Leaves())
	}
	p, err = r.Resolve(snap, w.key(w.orgA, ""), "c/m3", Input{})
	must(t, err)
	if p.Via() != ViaSlug || p.ConfigID() != "" || p.Leaves()[0].Slug != "c/m3" {
		t.Errorf("slug: via=%s leaves=%v", p.Via(), p.Leaves())
	}
}

func TestResolveSlugSplitsOnFirstSlash(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "huggingface/meta-llama/Llama-3.1-8B", true)
	p, err := New(Options{}).Resolve(w.snap(), w.key(w.orgA, ""), "huggingface/meta-llama/Llama-3.1-8B", Input{})
	must(t, err)
	l := p.Leaves()[0]
	if l.Provider.Slug != "huggingface" || l.Model.Name != "meta-llama/Llama-3.1-8B" {
		t.Errorf("leaf = %s / %s", l.Provider.Slug, l.Model.Name)
	}
}

func TestResolveIsOrgScoped(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	w.model(w.orgB, "b/secret", true)
	w.alias(w.orgB, "theirs", w.config(w.orgB, "cfg", `{"model":"b/secret"}`))
	// Org A's config naming org B's model: the leaf must not bind.
	w.alias(w.orgA, "sneaky", w.config(w.orgA, "sneaky", `{"model":"b/secret"}`))
	snap := w.snap()
	r := New(Options{})
	k := w.key(w.orgA, "")
	for _, name := range []string{"b/secret", "theirs", "sneaky"} {
		_, err := r.Resolve(snap, k, name, Input{})
		if nt := noTarget(t, err); nt.Primary != ReasonNotFound && name != "theirs" {
			t.Errorf("%s: primary = %s", name, nt.Primary)
		}
	}
}

func TestResolveKeyConfigFromOtherOrgFailsClosed(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	other := w.config(w.orgB, "theirs", `{"model":"a/m1"}`)
	_, err := New(Options{}).Resolve(w.snap(), w.key(w.orgA, other), "a/m1", Input{})
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

func TestResolveDanglingKeyConfigFailsClosed(t *testing.T) {
	w := newWorld(t)
	_, err := New(Options{}).Resolve(w.snap(), w.key(w.orgA, "cfg_missing"), "a/m1", Input{})
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

func TestResolveInvalidConfigBodyFailsClosedAndIsCached(t *testing.T) {
	w := newWorld(t)
	w.alias(w.orgA, "bad", w.config(w.orgA, "bad", `{"model":"no-slash"}`))
	snap := w.snap()
	r := New(Options{})
	for range 5 {
		_, err := r.Resolve(snap, w.key(w.orgA, ""), "bad", Input{})
		if !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("err = %v, want ErrInvalidConfig", err)
		}
	}
	if n := r.cacheFor(snap).parses.Load(); n != 1 {
		t.Errorf("parses = %d, want 1 per snapshot", n)
	}
	// A new snapshot parses again.
	_, _ = r.Resolve(w.snap(), w.key(w.orgA, ""), "bad", Input{})
	if n := r.cur.Load().parses.Load(); n != 1 {
		t.Errorf("new snapshot parses = %d, want 1", n)
	}
}

func TestResolveNoTargetPrimaryReason(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	w.model(w.orgA, "b/m2", true)
	w.alias(w.orgA, "both", w.config(w.orgA, "both", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`))
	snap := w.snap()
	r := New(Options{})
	k := w.key(w.orgA, "")

	_, err := r.Resolve(snap, k, "both", Input{Deny: denyList{"*"}})
	if nt := noTarget(t, err); nt.Primary != ReasonDenied || nt.Counts[ReasonDenied] != 2 {
		t.Errorf("all denied: %+v", nt)
	}
	_, err = r.Resolve(snap, k, "both", Input{Deny: denyList{"a/*"}, Check: func(l *Leaf) Reason {
		if l.Slug == "b/m2" {
			return ReasonUnsupported
		}
		return ReasonNone
	}})
	if nt := noTarget(t, err); nt.Primary != ReasonUnavailable || nt.Counts[ReasonDenied] != 1 || nt.Counts[ReasonUnsupported] != 1 {
		t.Errorf("mixed: %+v", nt)
	}
}

func TestResolveCheckHookReasons(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	snap := w.snap()
	r := New(Options{})
	for _, reason := range []Reason{ReasonUnsupported, ReasonMisconfigured} {
		_, err := r.Resolve(snap, w.key(w.orgA, ""), "a/m1", Input{Check: func(*Leaf) Reason { return reason }})
		if nt := noTarget(t, err); nt.Primary != reason || nt.Via != ViaSlug {
			t.Errorf("reason %s: %+v", reason, nt)
		}
	}
}

func TestResolveDisabledProviderOrModelIsNotFound(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/off", false)
	w.model(w.orgA, "gone/m", true)
	w.disableProvider(w.orgA, "gone")
	snap := w.snap()
	for _, s := range []string{"a/off", "gone/m", "a/never-created"} {
		_, err := New(Options{}).Resolve(snap, w.key(w.orgA, ""), s, Input{})
		if nt := noTarget(t, err); nt.Primary != ReasonNotFound {
			t.Errorf("%s: primary = %s", s, nt.Primary)
		}
	}
}

func TestCacheDoesNotRewindToOlderSnapshot(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	w.alias(w.orgA, "x", w.config(w.orgA, "x", `{"model":"a/m1"}`))
	old, cur := w.snap(), w.snap()
	r := New(Options{})
	k := w.key(w.orgA, "")
	_, _ = r.Resolve(cur, k, "x", Input{})
	shared := r.cur.Load()
	_, _ = r.Resolve(old, k, "x", Input{})
	if r.cur.Load() != shared || shared.snap != cur {
		t.Error("an older snapshot replaced the shared cache")
	}
}

func TestCacheReflectsNewSnapshot(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	cfg := w.config(w.orgA, "x", `{"model":"a/m1"}`)
	w.alias(w.orgA, "x", cfg)
	r := New(Options{})
	k := w.key(w.orgA, "")
	p, err := r.Resolve(w.snap(), k, "x", Input{})
	must(t, err)
	if p.Leaves()[0].Slug != "a/m1" {
		t.Fatal("first snapshot")
	}
	w.model(w.orgA, "b/m2", true)
	_, err = w.st.UpdateConfig(t.Context(), mustCfg(t, w, cfg, `{"model":"b/m2"}`))
	must(t, err)
	p, err = r.Resolve(w.snap(), k, "x", Input{})
	must(t, err)
	if p.Leaves()[0].Slug != "b/m2" {
		t.Errorf("new snapshot still routes to %s", p.Leaves()[0].Slug)
	}
}

func TestResolveConcurrent(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	w.alias(w.orgA, "x", w.config(w.orgA, "x", `{"model":"a/m1"}`))
	snaps := []*snapshot.Snapshot{w.snap(), w.snap(), w.snap()}
	r := New(Options{})
	k := w.key(w.orgA, "")
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // swaps snapshots while the others resolve
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			_, _ = r.Resolve(snaps[i%len(snaps)], k, "x", Input{})
		}
	}()
	var rw sync.WaitGroup
	for range 32 {
		rw.Add(1)
		go func() {
			defer rw.Done()
			for i := range 200 {
				p, err := r.Resolve(snaps[i%len(snaps)], k, "x", Input{})
				if err != nil || p.Leaves()[0].Slug != "a/m1" {
					t.Errorf("resolve: %v", err)
					return
				}
			}
		}()
	}
	rw.Wait()
	stop.Store(true)
	wg.Wait()
}
