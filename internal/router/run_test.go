package router

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

// planFor resolves body through an alias in a fresh world holding slugs.
func planFor(t *testing.T, r *Router, body string, slugs ...string) *Plan {
	t.Helper()
	w := newWorld(t)
	for _, s := range slugs {
		w.model(w.orgA, s, true)
	}
	w.alias(w.orgA, "x", w.config(w.orgA, "x", body))
	p, err := r.Resolve(w.snap(), w.key(w.orgA, ""), "x", Input{})
	must(t, err)
	return p
}

const twoFallback = `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`

type healthLog struct {
	mu   sync.Mutex
	logs []string
}

func (h *healthLog) Allow(*Leaf) bool { return true }
func (h *healthLog) Admit(*Leaf) bool { return true }
func (h *healthLog) Report(l *Leaf, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.logs = append(h.logs, l.Slug+":ok")
	} else {
		h.logs = append(h.logs, l.Slug+":"+string(gwerr.KindOf(err)))
	}
}

func TestRunNeverRetriesAfterOpen(t *testing.T) {
	r := New(Options{Sleep: (&sleepRecorder{}).sleep})
	p := planFor(t, r, `{"model":"a/m1","retry":{"attempts":3}}`, "a/m1")
	calls := 0
	res, err := r.Run(t.Context(), p, func(context.Context, *Leaf) error { calls++; return nil })
	must(t, err)
	defer res.Cancel()
	if calls != 1 || res.Attempts != 1 || res.Ctx == nil {
		t.Errorf("calls=%d attempts=%d", calls, res.Attempts)
	}
	// Whatever happens to the stream later happens outside Run; the router has
	// no hook to retry it.
	if res.Ctx.Err() != nil {
		t.Error("the winning attempt context must stay live for the stream")
	}
}

func TestRunClientCancelStopsImmediately(t *testing.T) {
	h := &healthLog{}
	r := New(Options{Health: h, Sleep: (&sleepRecorder{}).sleep})
	p := planFor(t, r, `{"strategy":{"mode":"fallback"},"retry":{"attempts":2},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`, "a/m1", "b/m2")
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	_, err := r.Run(ctx, p, func(ctx context.Context, _ *Leaf) error {
		calls++
		cancel()
		return gwerr.Wrap(gwerr.KindRetryable, ctx.Err())
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Errorf("err=%v calls=%d", err, calls)
	}
	if len(h.logs) != 0 {
		t.Errorf("client cancellation was reported to health: %v", h.logs)
	}
}

func TestRunClientCancelDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r := New(Options{Sleep: func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}})
	p := planFor(t, r, `{"model":"a/m1","retry":{"attempts":3}}`, "a/m1")
	calls := 0
	_, err := r.Run(ctx, p, func(context.Context, *Leaf) error { calls++; return httpErr(503, 0) })
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Errorf("err=%v calls=%d", err, calls)
	}
}

func TestRunTimeoutErrorIsDeadlineExceeded(t *testing.T) {
	r := New(Options{DefaultTimeout: 15 * time.Millisecond})
	p := planFor(t, r, `{"model":"a/m1"}`, "a/m1")
	res, err := r.Run(t.Context(), p, func(ctx context.Context, _ *Leaf) error {
		<-ctx.Done()
		return gwerr.Wrap(gwerr.KindUpstream, ctx.Err())
	})
	var ge *gwerr.Error
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable {
		t.Fatalf("err = %v", err)
	}
	if len(res.Trail) != 1 || !res.Trail[0].Timeout {
		t.Errorf("trail = %+v", res.Trail)
	}
}

func TestRunResultCancelReleasesAttemptContext(t *testing.T) {
	r := New(Options{})
	for _, body := range []string{`{"model":"a/m1"}`, `{"model":"a/m1","total_timeout_ms":60000}`} {
		p := planFor(t, r, body, "a/m1")
		res, err := r.Run(t.Context(), p, func(context.Context, *Leaf) error { return nil })
		must(t, err)
		if res.Ctx.Err() != nil {
			t.Fatal("context cancelled before Cancel")
		}
		res.Cancel()
		if res.Ctx.Err() == nil {
			t.Errorf("%s: Cancel did not release the attempt context", body)
		}
	}
}

func TestRunHealthReportedPerAttempt(t *testing.T) {
	h := &healthLog{}
	r := New(Options{Health: h, Sleep: (&sleepRecorder{}).sleep})
	p := planFor(t, r, `{"strategy":{"mode":"fallback"},"retry":{"attempts":1},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`, "a/m1", "b/m2")
	n := 0
	_, err := r.Run(t.Context(), p, func(context.Context, *Leaf) error {
		n++
		if n < 3 {
			return httpErr(503, 0)
		}
		return nil
	})
	must(t, err)
	want := []string{"a/m1:retryable", "a/m1:retryable", "b/m2:ok"}
	if !reflect.DeepEqual(h.logs, want) {
		t.Errorf("health = %v, want %v", h.logs, want)
	}
}

func TestRunAttemptsAndFallbacksCounted(t *testing.T) {
	r := New(Options{Sleep: (&sleepRecorder{}).sleep})
	p := planFor(t, r, `{"strategy":{"mode":"fallback"},"retry":{"attempts":1},"targets":[{"model":"a/m1"},{"model":"b/m2"}]}`, "a/m1", "b/m2")
	n := 0
	res, err := r.Run(t.Context(), p, func(context.Context, *Leaf) error {
		n++
		if n < 3 {
			return httpErr(503, 0)
		}
		return nil
	})
	must(t, err)
	if res.Attempts != 3 || res.Fallbacks != 1 || len(res.Trail) != 3 || res.Leaf.Slug != "b/m2" {
		t.Errorf("attempts=%d fallbacks=%d trail=%d leaf=%s", res.Attempts, res.Fallbacks, len(res.Trail), res.Leaf.Slug)
	}
}

func TestRunSharedRequestNotMutated(t *testing.T) {
	// The router hands the attempt function only the leaf and a context, so it
	// has no request to mutate; the leaf itself must come back unchanged.
	r := New(Options{})
	p := planFor(t, r, twoFallback, "a/m1", "b/m2")
	before := *p.Leaves()[0]
	_, _ = r.Run(t.Context(), p, func(_ context.Context, l *Leaf) error { return httpErr(503, 0) })
	if *p.Leaves()[0] != before {
		t.Error("leaf changed during Run")
	}
}

func TestRunTrailHasNoBodies(t *testing.T) {
	want := map[string]reflect.Kind{"Slug": reflect.String, "Try": reflect.Int, "Kind": reflect.String, "Status": reflect.Int, "Timeout": reflect.Bool}
	typ := reflect.TypeFor[Attempt]()
	if typ.NumField() != len(want) {
		t.Fatalf("Attempt has %d fields, want %d", typ.NumField(), len(want))
	}
	for i := range typ.NumField() {
		f := typ.Field(i)
		if k, ok := want[f.Name]; !ok || f.Type.Kind() != k {
			t.Errorf("unexpected field %s %s", f.Name, f.Type)
		}
	}
}

func TestRunNoUsableLeafIsNoTarget(t *testing.T) {
	r := New(Options{Health: fakeHealth{down: map[string]bool{"a/m1": true}}})
	p := planFor(t, r, `{"model":"a/m1"}`, "a/m1")
	res, err := r.Run(t.Context(), p, func(context.Context, *Leaf) error { t.Fatal("must not call"); return nil })
	if nt := noTarget(t, err); nt.Primary != ReasonCircuitOpen || res.Attempts != 0 {
		t.Errorf("nt=%+v attempts=%d", nt, res.Attempts)
	}
}

func TestLoadBalanceDistribution(t *testing.T) {
	pcg := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a seeded, deterministic sequence is the point of this test
	r := New(Options{Rand: pcg.Float64})
	p := planFor(t, r, `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m1","weight":0.7},{"model":"b/m2","weight":0.3}]}`, "a/m1", "b/m2")
	hits := map[string]int{}
	const n = 10000
	for range n {
		_, err := r.Run(t.Context(), p, func(_ context.Context, l *Leaf) error { hits[l.Slug]++; return nil })
		must(t, err)
	}
	if got := float64(hits["a/m1"]) / n; math.Abs(got-0.7) > 0.02 {
		t.Errorf("a/m1 share = %.3f, want 0.70 ± 0.02", got)
	}
}
