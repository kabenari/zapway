package router

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
)

// TestHotPathRouterNoDBCall closes the store, then resolves and runs plans from
// many goroutines. Anything that reached for the database would fail.
func TestHotPathRouterNoDBCall(t *testing.T) {
	w := newWorld(t)
	for _, s := range []string{"a/m1", "b/m2", "c/m3"} {
		w.model(w.orgA, s, true)
	}
	keyCfg := w.config(w.orgA, "k", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`)
	w.alias(w.orgA, "x", w.config(w.orgA, "x", `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`))
	w.alias(w.orgA, "h", w.config(w.orgA, "h", `{"strategy":{"mode":"headroom","saver":{"at_percent":50,"model":"c/m3"}},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`))
	snap := w.snap()
	must(t, w.st.Close())
	pingCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := w.st.Ping(pingCtx); err == nil {
		t.Fatal("store still answers after Close; the test proves nothing")
	}

	r := New(Options{})
	keys := []struct {
		cfg, model string
	}{{keyCfg, "anything"}, {"", "x"}, {"", "c/m3"}, {"", "h"}}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				k := keys[i%len(keys)]
				p, err := r.Resolve(snap, w.key(w.orgA, k.cfg), k.model, Input{})
				if err != nil {
					t.Errorf("resolve: %v", err)
					return
				}
				res, err := r.Run(context.Background(), p, func(context.Context, *Leaf) error { return nil })
				if err != nil {
					t.Errorf("run: %v", err)
					return
				}
				res.Cancel()
			}
		}()
	}
	wg.Wait()
}

type benchWorld struct {
	snap *snapshot.Snapshot
	key  *snapshot.Key
}

func newBenchWorld(b *testing.B) benchWorld {
	w := newWorld(b)
	w.model(w.orgA, "a/m1", true)
	w.model(w.orgA, "b/m2", true)
	w.alias(w.orgA, "x", w.config(w.orgA, "x", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`))
	return benchWorld{snap: w.snap(), key: w.key(w.orgA, "")}
}

func BenchmarkResolveCached(b *testing.B) {
	w := newBenchWorld(b)
	snap, key := w.snap, w.key
	r := New(Options{})
	if _, err := r.Resolve(snap, key, "x", Input{}); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := r.Resolve(snap, key, "x", Input{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRunSingleLeaf(b *testing.B) {
	w := newBenchWorld(b)
	r := New(Options{})
	p, err := r.Resolve(w.snap, w.key, "a/m1", Input{})
	if err != nil {
		b.Fatal(err)
	}
	fn := func(context.Context, *Leaf) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		res, err := r.Run(context.Background(), p, fn)
		if err != nil {
			b.Fatal(err)
		}
		res.Cancel()
	}
}
