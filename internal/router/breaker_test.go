package router

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/pkg/gwerr"
)

func breakerAt(now *time.Time) *Breaker {
	return NewBreaker(BreakerOptions{Now: func() time.Time { return *now }})
}

func testLeaf(upstream string) *Leaf {
	return &Leaf{Slug: "a/" + upstream, Provider: &snapshot.Provider{ID: "p"}, Model: &snapshot.Model{UpstreamID: upstream}}
}

func fail(b *Breaker, l *Leaf, status, n int) {
	for range n {
		b.Report(l, gwerr.FromStatus(status, nil, "", ""))
	}
}

func TestBreakerOpensProbesAndCloses(t *testing.T) {
	now := time.Unix(1000, 0)
	b, l := breakerAt(&now), testLeaf("m")

	fail(b, l, 503, breakerFailures-1)
	if !b.Allow(l) {
		t.Fatal("open below the threshold")
	}
	fail(b, l, 503, 1)
	if b.Allow(l) || b.Admit(l) {
		t.Fatal("not open at the threshold")
	}
	if !b.Allow(testLeaf("other")) {
		t.Error("another deployment is affected")
	}

	now = now.Add(breakerOpen)
	for range 2 {
		if !b.Allow(l) {
			t.Fatal("no probe due, or Allow claimed it")
		}
	}
	if !b.Admit(l) || b.Admit(l) || b.Allow(l) {
		t.Fatal("want exactly one probe")
	}
	fail(b, l, 503, 1)
	now = now.Add(breakerOpen - time.Second)
	if b.Allow(l) {
		t.Fatal("a failed probe must keep it open")
	}

	now = now.Add(time.Second)
	if !b.Admit(l) {
		t.Fatal("no second probe")
	}
	b.Report(l, nil)
	for range 2 {
		if !b.Admit(l) {
			t.Fatal("not closed after a successful probe")
		}
	}
}

func TestBreakerWhatCounts(t *testing.T) {
	now := time.Unix(1000, 0)
	b := breakerAt(&now)

	for _, status := range []int{400, 404, 429} {
		l := testLeaf("ignored")
		fail(b, l, status, 2*breakerFailures)
		if !b.Allow(l) {
			t.Errorf("%d opened the circuit", status)
		}
	}
	for i, status := range []int{401, 500, 505} {
		l := testLeaf(string(rune('a' + i)))
		fail(b, l, status, breakerFailures)
		if b.Allow(l) {
			t.Errorf("%d did not open the circuit", status)
		}
	}

	l := testLeaf("reset")
	fail(b, l, 500, breakerFailures-1)
	b.Report(l, nil)
	fail(b, l, 500, breakerFailures-1)
	if !b.Allow(l) {
		t.Error("a success did not reset the count")
	}

	l = testLeaf("window")
	fail(b, l, 500, breakerFailures-1)
	now = now.Add(breakerWindow + time.Second)
	fail(b, l, 500, 1)
	if !b.Allow(l) {
		t.Error("old failures still count")
	}

	l = testLeaf("limited")
	fail(b, l, 500, breakerFailures)
	now = now.Add(breakerOpen)
	b.Admit(l)
	fail(b, l, 429, 1)
	for range 2 {
		if !b.Admit(l) {
			t.Error("a rate-limited probe must close the circuit")
		}
	}
}

func TestBreakerEndsRetries(t *testing.T) {
	now := time.Unix(1000, 0)
	b := breakerAt(&now)
	r := New(Options{Health: b, Sleep: (&sleepRecorder{}).sleep})
	p := planFor(t, r, `{"model":"a/m","retry":{"attempts":5}}`, "a/m")
	fail(b, p.Leaves()[0], 503, breakerFailures-2)
	if got := served(t, r, p, map[string]error{"a/m": httpErr(503, 0)}); len(got) != 2 {
		t.Errorf("tries = %v, want to stop when the circuit opens", got)
	}
}

func TestBreakerLoadBalanceRepicksAfterLostProbe(t *testing.T) {
	r := New(Options{Health: lostProbe{}, Rand: scriptRand(0, 0)})
	p := planFor(t, r, `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`, "a/m", "b/m")
	var tried []string
	res, err := r.Run(t.Context(), p, func(_ context.Context, l *Leaf) error {
		tried = append(tried, l.Slug)
		return nil
	})
	res.Cancel()
	if err != nil || !slices.Equal(tried, []string{"b/m"}) {
		t.Errorf("tried %v, err %v", tried, err)
	}
}

// lostProbe allows every leaf but refuses a/m at attempt time.
type lostProbe struct{ nopHealth }

func (lostProbe) Admit(l *Leaf) bool { return l.Slug != "a/m" }
