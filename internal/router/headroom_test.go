package router

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

// fakeSignals holds room by slug and commitment ends by provider slug.
type fakeSignals struct {
	mu    sync.Mutex
	rooms map[string]float64
	ends  map[string]time.Time
}

func (f *fakeSignals) Room(l *Leaf) (float64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rooms[l.Slug]
	return r, ok
}

func (f *fakeSignals) Commitment(providerID string) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.ends[providerID]
	return t, ok
}

const (
	head2 = `{"strategy":{"mode":"headroom"},"targets":[{"model":"a/m","weight":3},{"model":"b/m"}]}`
	head3 = `{"strategy":{"mode":"headroom"},"targets":[{"model":"a/m"},{"model":"b/m"},{"model":"c/m"}]}`
	saved = `{"strategy":{"mode":"headroom","saver":{"at_percent":80,"model":"c/m"}},"targets":[{"model":"a/m"},{"model":"b/m"}]}`
)

// pick runs p and returns the slugs tried and why the first was first.
func pick(t *testing.T, r *Router, p *Plan, errs map[string]error) ([]string, string) {
	t.Helper()
	var tried []string
	res, _ := r.Run(t.Context(), p, func(_ context.Context, l *Leaf) error {
		tried = append(tried, l.Slug)
		return errs[l.Slug]
	})
	res.Cancel()
	return tried, res.RouteReason
}

func providerOf(p *Plan, slug string) string {
	for _, l := range p.Leaves() {
		if l.Slug == slug {
			return l.Provider.ID
		}
	}
	return ""
}

// share counts the first pick of n runs.
func share(t *testing.T, r *Router, p *Plan, n int) (map[string]int, string) {
	t.Helper()
	hits, why := map[string]int{}, ""
	for range n {
		tried, w := pick(t, r, p, nil)
		hits[tried[0]]++
		why = w
	}
	return hits, why
}

func seeded() func() float64 { return rand.New(rand.NewPCG(1, 2)).Float64 } //nolint:gosec // a fixed seed keeps the shares stable

func TestHeadroomWeightsWithoutData(t *testing.T) {
	r := New(Options{Rand: seeded()})
	hits, why := share(t, r, planFor(t, r, head2, "a/m", "b/m"), 4000)
	if math.Abs(float64(hits["a/m"])/4000-0.75) > 0.03 || why != RouteWeights {
		t.Errorf("hits = %v, why = %q, want 3:1 by weights", hits, why)
	}
}

func TestHeadroomRoom(t *testing.T) {
	sig := &fakeSignals{rooms: map[string]float64{"a/m": 0.1, "b/m": 0.9}}
	r := New(Options{Rand: seeded(), Signals: sig})
	p := planFor(t, r, head2, "a/m", "b/m")
	// weight x room: 0.3 against 0.9.
	hits, why := share(t, r, p, 4000)
	if math.Abs(float64(hits["b/m"])/4000-0.75) > 0.03 || why != RouteRoom {
		t.Errorf("hits = %v, why = %q", hits, why)
	}
	// Under 5% goes last, and is still tried when the other fails.
	sig.rooms = map[string]float64{"a/m": 0.04}
	for range 20 {
		if tried, _ := pick(t, r, p, nil); tried[0] != "b/m" {
			t.Fatalf("a target under 5%% room was picked first: %v", tried)
		}
	}
	if tried, _ := pick(t, r, p, map[string]error{"b/m": httpErr(503, 0)}); !slices.Equal(tried, []string{"b/m", "a/m"}) {
		t.Errorf("tried %v", tried)
	}
}

func TestHeadroomCommitment(t *testing.T) {
	sig := &fakeSignals{}
	r := New(Options{Rand: seeded(), Signals: sig})
	p := planFor(t, r, head3, "a/m", "b/m", "c/m")
	now := time.Now()
	sig.ends = map[string]time.Time{providerOf(p, "c/m"): now.Add(48 * time.Hour), providerOf(p, "b/m"): now.Add(24 * time.Hour)}
	for range 30 {
		tried, why := pick(t, r, p, map[string]error{"b/m": httpErr(400, 0)})
		if !slices.Equal(tried, []string{"b/m"}) || why != RouteCommitment {
			t.Fatalf("tried %v (%s), want the earliest end only: a bad request does not fall back", tried, why)
		}
	}
	// A full commitment target is passed over.
	sig.rooms = map[string]float64{"b/m": 0}
	if tried, why := pick(t, r, p, nil); tried[0] != "c/m" || why != RouteCommitment {
		t.Errorf("full credit target: tried %v (%s)", tried, why)
	}
	// A failing one falls to the next, keeps the first word, then rests.
	sig.rooms = nil
	tried, why := pick(t, r, p, map[string]error{"b/m": httpErr(503, 0)})
	if !slices.Equal(tried, []string{"b/m", "c/m"}) || why != RouteCommitment {
		t.Errorf("failover: tried %v (%s)", tried, why)
	}
	if tried, _ := pick(t, r, p, nil); tried[0] != "c/m" {
		t.Errorf("failing credit target was picked again: %v", tried)
	}
}

func TestHeadroomSaver(t *testing.T) {
	w := newWorld(t)
	for _, s := range []string{"a/m", "b/m", "c/m"} {
		w.model(w.orgA, s, true)
	}
	w.alias(w.orgA, "x", w.config(w.orgA, "x", saved))
	w.alias(w.orgA, "gone", w.config(w.orgA, "gone", `{"strategy":{"mode":"headroom","saver":{"at_percent":80,"model":"c/none"}},"targets":[{"model":"a/m"}]}`))
	snap := w.snap()
	used := 80
	use := saverFunc(func(at int, _ *Leaf) bool { return used >= at })
	resolve := func(r *Router, alias string, in Input) ([]string, string) {
		t.Helper()
		p, err := r.Resolve(snap, w.key(w.orgA, ""), alias, in)
		must(t, err)
		var slugs []string
		for _, l := range p.Servable() {
			slugs = append(slugs, l.Slug)
		}
		_, why := pick(t, r, p, nil)
		return slugs, why
	}
	r := New(Options{})
	// At the share: the plan holds the saver only, so only it is priced.
	if slugs, why := resolve(r, "x", Input{Saver: use}); !slices.Equal(slugs, []string{"c/m"}) || why != RouteBudgetSaver {
		t.Errorf("at the share: %v %q", slugs, why)
	}
	normal := []string{"a/m", "b/m"}
	used = 79
	if slugs, why := resolve(r, "x", Input{Saver: use}); !slices.Equal(slugs, normal) || why != RouteWeights {
		t.Errorf("under the share: %v %q", slugs, why)
	}
	used = 90
	for name, in := range map[string]Input{
		"no budget signal": {},
		"denied":           {Saver: use, Deny: denyList{"c/m"}},
		"cannot serve": {Saver: use, Check: func(l *Leaf) Reason {
			if l.Slug == "c/m" {
				return ReasonUnsupported
			}
			return ReasonNone
		}},
	} {
		if slugs, _ := resolve(r, "x", in); !slices.Equal(slugs, normal) {
			t.Errorf("%s: %v, want the normal targets", name, slugs)
		}
	}
	if slugs, _ := resolve(r, "gone", Input{Saver: use}); !slices.Equal(slugs, []string{"a/m"}) {
		t.Errorf("unknown saver: %v", slugs)
	}
	open := New(Options{Health: circuitOpen("c/m")})
	if slugs, _ := resolve(open, "x", Input{Saver: use}); !slices.Equal(slugs, normal) {
		t.Errorf("open circuit: %v", slugs)
	}
}

type saverFunc func(int, *Leaf) bool

func (f saverFunc) Saves(at int, l *Leaf) bool { return f(at, l) }

type circuitOpen string

func (c circuitOpen) Allow(l *Leaf) bool { return l.Slug != string(c) }
func (c circuitOpen) Admit(l *Leaf) bool { return c.Allow(l) }
func (circuitOpen) Report(*Leaf, error)  {}

func TestHeadroomNothingAfterFirstByte(t *testing.T) {
	r := New(Options{})
	p := planFor(t, r, head2, "a/m", "b/m")
	calls := 0
	res, err := r.Run(t.Context(), p, func(context.Context, *Leaf) error { calls++; return nil })
	must(t, err)
	res.Cancel()
	if calls != 1 {
		t.Errorf("calls = %d after the stream opened", calls)
	}
	res, err = r.Run(t.Context(), p, func(context.Context, *Leaf) error { return httpErr(503, 0) })
	var ge *gwerr.Error
	if !errors.As(err, &ge) || res.Attempts != 2 {
		t.Errorf("err = %v, attempts = %d, want both targets tried", err, res.Attempts)
	}
}

// A config without the mode reports no reason and does not ask for signals.
func TestOtherModesHaveNoReason(t *testing.T) {
	r := New(Options{Signals: panicSignals{}})
	p := planFor(t, r, rr3, "a/m", "b/m", "c/m")
	if _, why := pick(t, r, p, nil); why != "" || p.Headroom() {
		t.Errorf("why = %q, headroom = %v", why, p.Headroom())
	}
}

type panicSignals struct{}

func (panicSignals) Room(*Leaf) (float64, bool)          { panic("asked") }
func (panicSignals) Commitment(string) (time.Time, bool) { panic("asked") }

func TestHeadroomPinAndZeroWeight(t *testing.T) {
	r := New(Options{})
	p := planFor(t, r, `{"strategy":{"mode":"headroom"},"targets":[{"model":"a/m"},{"model":"b/m","weight":0}]}`, "a/m", "b/m")
	if got := p.Servable(); len(got) != 1 || got[0].Slug != "a/m" {
		t.Errorf("servable = %v", got)
	}
	if _, ok := p.Pin("b/m", providerOf(p, "b/m")); ok {
		t.Error("pinned a target turned off")
	}
}

func BenchmarkPick(b *testing.B) {
	for name, mode := range map[string]string{"loadbalance": "loadbalance", "headroom": "headroom"} {
		b.Run(name, func(b *testing.B) {
			w := newWorld(b)
			w.model(w.orgA, "a/m1", true)
			w.model(w.orgA, "b/m2", true)
			w.alias(w.orgA, "x", w.config(w.orgA, "x", `{"strategy":{"mode":"`+mode+`"},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`))
			r := New(Options{Signals: &fakeSignals{rooms: map[string]float64{"a/m1": 0.5, "b/m2": 0.8}}})
			p, err := r.Resolve(w.snap(), w.key(w.orgA, ""), "x", Input{})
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
		})
	}
}
