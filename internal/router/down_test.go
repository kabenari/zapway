package router

import (
	"slices"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/gwerr"
)

func TestDownListsProvidersThatStoppedAnswering(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b := NewBreaker(BreakerOptions{Now: func() time.Time { return now }})
	provider := &snapshot.Provider{ID: "p1", OrgID: "o", Slug: "oa"}
	leaf := func(model string) *Leaf {
		return &Leaf{Slug: "oa/" + model, Provider: provider, Model: &snapshot.Model{UpstreamID: model}}
	}
	fail := func(model string) {
		for range breakerFailures {
			b.Report(leaf(model), &gwerr.Error{Kind: gwerr.KindUpstream})
		}
	}
	fail("a")
	got := b.Down()
	if len(got) != 1 || got[0].OrgID != "o" || got[0].Slug != "oa" || !slices.Equal(got[0].Models, []string{"a"}) || !got[0].Since.Equal(now) {
		t.Fatalf("Down = %+v", got)
	}
	// Reading changes nothing.
	if b.Allow(leaf("a")) || !b.Allow(leaf("b")) {
		t.Fatal("Down changed the circuits")
	}
	// Another model answers: the provider is up.
	now = now.Add(time.Second)
	b.Report(leaf("b"), nil)
	if got := b.Down(); len(got) != 0 {
		t.Fatalf("Down after an answer = %+v", got)
	}
	now = now.Add(time.Second)
	fail("b")
	if got := b.Down(); len(got) != 1 || !slices.Equal(got[0].Models, []string{"a", "b"}) {
		t.Fatalf("Down = %+v", got)
	}
}
