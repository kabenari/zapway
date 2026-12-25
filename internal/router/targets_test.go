package router

import (
	"errors"
	"slices"
	"testing"
)

func TestAliasTargets(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{"single model", `{"model":"a/m1"}`, []string{"a/m1"}},
		{"condition branches follow the root leaves", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m1"},{"model":"b/m2"}],"conditions":[{"if":{"stream":true},"then":{"model":"c/m3"}}]}`, []string{"a/m1", "b/m2", "c/m3"}},
		{"duplicates removed", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m1"},{"model":"a/m1"}],"conditions":[{"if":{"stream":true},"then":{"model":"a/m1"}}]}`, []string{"a/m1"}},
		{"nested groups", `{"strategy":{"mode":"fallback"},"targets":[{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m1","weight":1},{"model":"b/m2","weight":1}]},{"model":"c/m3"}]}`, []string{"a/m1", "b/m2", "c/m3"}},
		{"nested slug keeps its slash", `{"model":"huggingface/meta-llama/Llama-3.1-8B"}`, []string{"huggingface/meta-llama/Llama-3.1-8B"}},
		{"unknown model still listed", `{"model":"ghost/none"}`, []string{"ghost/none"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.model(w.orgA, "a/m1", true)
			w.alias(w.orgA, "al", w.config(w.orgA, "al", tt.body))
			snap := w.snap()
			r := New(Options{})
			a, ok := snap.Alias(w.orgA, "al")
			if !ok {
				t.Fatal("alias missing")
			}
			got, err := r.AliasTargets(snap, a)
			if err != nil {
				t.Fatalf("AliasTargets: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("AliasTargets = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAliasTargetsInvalidConfigWrapsErrInvalidConfig(t *testing.T) {
	w := newWorld(t)
	w.alias(w.orgA, "bad", w.config(w.orgA, "bad", `{"model":"no-slash"}`))
	snap := w.snap()
	a, _ := snap.Alias(w.orgA, "bad")
	if _, err := New(Options{}).AliasTargets(snap, a); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

func TestAliasTargetsUsesCompileCache(t *testing.T) {
	w := newWorld(t)
	w.model(w.orgA, "a/m1", true)
	w.alias(w.orgA, "al", w.config(w.orgA, "al", `{"model":"a/m1"}`))
	snap := w.snap()
	r := New(Options{})
	a, _ := snap.Alias(w.orgA, "al")
	for range 5 {
		if _, err := r.AliasTargets(snap, a); err != nil {
			t.Fatal(err)
		}
	}
	// Resolve shares the same compile cache as the listing.
	if _, err := r.Resolve(snap, w.key(w.orgA, ""), "al", Input{}); err != nil {
		t.Fatal(err)
	}
	if n := r.cacheFor(snap).parses.Load(); n != 1 {
		t.Errorf("parses = %d, want 1 per snapshot", n)
	}
}
