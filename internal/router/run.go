package router

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
)

const defaultAttemptTimeout = 30 * time.Second

// Options configure a Router. Zero values mean the default.
type Options struct {
	Health         Health        // default: every leaf is allowed
	DefaultTimeout time.Duration // per attempt when a config sets none; default 30s
	// Sleep waits for d or until ctx is done, returning ctx's error then.
	// Tests inject a recorder.
	Sleep  func(ctx context.Context, d time.Duration) error
	Rand   func() float64   // [0,1); default math/rand/v2 Float64; tests inject a sequence
	Now    func() time.Time // times deployment rests; default time.Now
	Logger *slog.Logger
	// Signals is what headroom picks go by; nil: only the weights decide.
	Signals Signals
}

// Router resolves requests to plans and runs them. It is safe for concurrent
// use and holds no per-request state.
type Router struct {
	health  Health
	timeout time.Duration
	sleep   func(ctx context.Context, d time.Duration) error
	rnd     func() float64
	log     *slog.Logger
	cur     atomic.Pointer[ccache]
	now     func() time.Time
	rot     rotations
	signals Signals
}

// New returns a Router.
func New(o Options) *Router {
	r := &Router{health: o.Health, timeout: o.DefaultTimeout, sleep: o.Sleep, rnd: o.Rand, log: o.Logger, now: o.Now, signals: o.Signals}
	if r.now == nil {
		r.now = time.Now
	}
	if r.health == nil {
		r.health = nopHealth{}
	}
	if r.signals == nil {
		r.signals = nopSignals{}
	}
	if r.timeout <= 0 {
		r.timeout = defaultAttemptTimeout
	}
	if r.sleep == nil {
		r.sleep = sleepCtx
	}
	if r.rnd == nil {
		r.rnd = rand.Float64
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	return r
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// AttemptFunc makes one upstream attempt against l and records the result in
// the caller's closure. It must return a nil error interface on success. For a
// stream it returns once the stream is open (the adapter has read the first
// frame), so a returned nil means no byte has reached the client yet.
type AttemptFunc func(ctx context.Context, l *Leaf) error

// Attempt is the metadata of one upstream try. It carries no bodies.
type Attempt struct {
	Slug    string
	Try     int // 0 for the first try of a leaf
	Kind    gwerr.Kind
	Status  int
	Timeout bool
}

// Result describes a Run. It is non-nil even when Run fails.
type Result struct {
	Leaf      *Leaf              // the leaf that served, or the last one tried
	Ctx       context.Context    // the winning attempt's context; a stream must keep using it
	Cancel    context.CancelFunc // release the winning attempt's context; call it when done
	Attempts  int                // upstream tries, retries included
	Fallbacks int                // distinct leaves tried minus one
	Trail     []Attempt          // per-attempt metadata, no bodies
	// RouteReason says why the first headroom pick chose as it did: one of the
	// Route constants, or "" when no headroom group ran.
	RouteReason string
	// Smart is true when a smart group served; SmartTarget is then the index of
	// its target in the config.
	Smart       bool
	SmartTarget int
}

// errSkipped means nothing under a node was attempted (every leaf was
// circuit-open).
var errSkipped = errors.New("router: skipped")

type run struct {
	r        *Router
	client   context.Context // the caller's context
	ctx      context.Context // client plus the total timeout
	fn       AttemptFunc
	timeout  time.Duration // per attempt where the config sets none
	res      *Result
	tried    map[*Leaf]struct{}
	deadline time.Time // zero: no total timeout
	totalHit atomic.Bool
}

// notSent reports an attempt the gateway refused before calling the upstream,
// such as a provider limit: an error in the chain with NotSent() true. It is
// not counted as an attempt, not retried and says nothing about the target.
func notSent(err error) bool {
	var n interface{ NotSent() bool }
	return errors.As(err, &n) && n.NotSent()
}

// Run executes p: walks the tree, retries a leaf, falls back and load-balances,
// all before the first byte. When fn returns nil Run returns at once, so there
// is no code path that retries after the open phase. The error is the last
// attempt's, or a *NoTargetError when nothing could be tried.
func (r *Router) Run(ctx context.Context, p *Plan, fn AttemptFunc) (*Result, error) {
	res := &Result{Cancel: func() {}}
	rn := &run{r: r, client: ctx, ctx: ctx, fn: fn, res: res, tried: map[*Leaf]struct{}{}, timeout: r.timeout}
	if p.attemptTimeout > 0 {
		rn.timeout = p.attemptTimeout
	}
	if p.total > 0 {
		tctx, cancel := context.WithCancel(ctx)
		rn.ctx = tctx
		rn.deadline = time.Now().Add(p.total)
		t := time.AfterFunc(p.total, func() { rn.totalHit.Store(true); cancel() })
		res.Cancel = cancel // the winning attempt chains its own cancel in front
		defer func() {
			// The total timeout bounds the pre-first-byte phase only, so the
			// timer stops either way. On success the winning attempt's context
			// derives from tctx, which lives until Result.Cancel.
			t.Stop()
			if res.Ctx == nil {
				cancel()
			}
		}()
	}
	ok, err := rn.exec(p.root)
	res.Fallbacks = max(len(rn.tried)-1, 0)
	if ok {
		return res, nil
	}
	if errors.Is(err, errSkipped) {
		return res, newNoTarget(p.via, map[Reason]int{ReasonCircuitOpen: 1})
	}
	return res, err
}

func (rn *run) exec(n *rnode) (bool, error) {
	if n.leaf != nil {
		return rn.leaf(n)
	}
	switch n.n.mode {
	case strategyLB:
		return rn.loadBalance(n)
	case strategyRR:
		return rn.roundRobin(n)
	case strategyHeadroom:
		return rn.headroom(n)
	case strategySmart:
		return rn.smart(n)
	default: // single and fallback walk children in order
		return rn.fallback(n)
	}
}

func (rn *run) fallback(n *rnode) (bool, error) {
	var last error
	for _, k := range n.kids {
		if rn.ctx.Err() != nil {
			break
		}
		ok, err := rn.exec(k)
		if ok {
			return true, nil
		}
		if errors.Is(err, errSkipped) {
			continue
		}
		last = err
		if rn.client.Err() != nil || !fallbackEligible(err, n.n.onStatus) {
			return false, err
		}
	}
	if last == nil {
		return false, errSkipped
	}
	return false, last
}

// healthy reports whether any leaf under n may be tried.
func (rn *run) healthy(n *rnode) bool {
	if n.leaf != nil {
		return rn.r.health.Allow(n.leaf)
	}
	return slices.ContainsFunc(n.kids, rn.healthy)
}

func (rn *run) loadBalance(n *rnode) (bool, error) {
	cands := make([]*rnode, 0, len(n.kids))
	sum := 0.0
	for _, k := range n.kids {
		if k.n.weight > 0 && rn.healthy(k) {
			cands = append(cands, k)
			sum += k.n.weight
		}
	}
	if len(cands) == 0 {
		return false, errSkipped
	}
	var refused error
	for {
		x := rn.r.rnd() * sum
		pick, acc := len(cands)-1, 0.0
		for i, k := range cands {
			acc += k.n.weight
			if acc > x {
				pick = i
				break
			}
		}
		ok, err := rn.exec(cands[pick])
		// Nothing was tried (another request took the probe, or the target is
		// at its limit): pick again.
		if notSent(err) && rn.ctx.Err() == nil {
			refused = err
		} else if !errors.Is(err, errSkipped) {
			return ok, err
		}
		if len(cands) == 1 {
			if refused != nil {
				return false, refused
			}
			return ok, err
		}
		sum -= cands[pick].n.weight
		cands = slices.Delete(cands, pick, pick+1)
	}
}

// leaf makes up to 1+attempts tries against one leaf.
func (rn *run) leaf(n *rnode) (bool, error) {
	l := n.leaf
	if !rn.r.health.Admit(l) {
		return false, errSkipped
	}
	rp := n.n.retry
	timeout := n.n.timeout
	if timeout <= 0 {
		timeout = rn.timeout
	}
	var err error
	for try := 0; try <= rp.attempts; try++ {
		if try > 0 {
			d := rn.backoff(rp, try, err)
			if !rn.deadline.IsZero() && time.Now().Add(d).After(rn.deadline) {
				return false, err
			}
			if serr := rn.r.sleep(rn.ctx, d); serr != nil {
				if rn.client.Err() != nil {
					return false, rn.client.Err()
				}
				return false, err
			}
		}
		var ok bool
		ok, err = rn.attempt(l, try, timeout)
		if ok {
			return true, nil
		}
		// A circuit that this failure opened, or left open, ends the retries.
		if notSent(err) || rn.ctx.Err() != nil || try == rp.attempts || !retryEligible(err, rp.onStatus) || !rn.r.health.Allow(l) {
			return false, err
		}
	}
	return false, err
}

func (rn *run) attempt(l *Leaf, try int, timeout time.Duration) (bool, error) {
	actx, cancel := context.WithCancel(rn.ctx)
	timer := time.AfterFunc(timeout, cancel)
	rn.res.Leaf = l
	rn.res.Attempts++
	rn.tried[l] = struct{}{}
	err := rn.fn(actx, l)
	fired := !timer.Stop()
	if err != nil && notSent(err) {
		cancel()
		rn.res.Attempts--
		return false, err
	}
	if err == nil {
		rn.r.health.Report(l, nil)
		rn.res.Trail = append(rn.res.Trail, Attempt{Slug: l.Slug, Try: try})
		rn.res.Ctx = actx
		extra := rn.res.Cancel
		rn.res.Cancel = func() { cancel(); extra() }
		return true, nil
	}
	cancel()
	if rn.client.Err() != nil {
		// The client left: no retry, no fallback, no health report.
		rn.res.Trail = append(rn.res.Trail, Attempt{Slug: l.Slug, Try: try, Kind: gwerr.KindOf(err)})
		return false, rn.client.Err()
	}
	timedOut := fired || rn.totalHit.Load()
	if timedOut {
		err = &gwerr.Error{Kind: gwerr.KindRetryable, Code: "timeout", Err: context.DeadlineExceeded}
	}
	a := Attempt{Slug: l.Slug, Try: try, Kind: gwerr.KindOf(err), Timeout: timedOut}
	var ge *gwerr.Error
	if errors.As(err, &ge) && ge != nil {
		a.Status = ge.Status
	}
	rn.res.Trail = append(rn.res.Trail, a)
	rn.r.health.Report(l, err)
	return false, err
}

// backoff is the sleep before retry number try (1-based) after err.
func (rn *run) backoff(rp retryPolicy, try int, err error) time.Duration {
	var d time.Duration
	switch rp.backoff {
	case backoffFixed:
		d = rp.delay
	case backoffExponential:
		d = rp.delay
		for i := 1; i < try && d < rp.maxDelay; i++ {
			d *= 2
		}
		d = min(d, rp.maxDelay)
	}
	if d > 0 {
		half := d / 2
		d = half + time.Duration(rn.r.rnd()*float64(half))
	}
	var ge *gwerr.Error
	if errors.As(err, &ge) && ge != nil && ge.RetryAfter > 0 {
		d = max(d, min(ge.RetryAfter, rp.maxDelay))
	}
	return d
}

func statusKind(err error) (int, gwerr.Kind) {
	var ge *gwerr.Error
	if errors.As(err, &ge) && ge != nil {
		return ge.Status, ge.Kind
	}
	return 0, gwerr.KindUpstream
}

// retryEligible says whether the same leaf is worth another try.
func retryEligible(err error, codes []int) bool {
	status, kind := statusKind(err)
	if len(codes) == 0 {
		return kind == gwerr.KindRetryable
	}
	if status != 0 {
		return slices.Contains(codes, status)
	}
	return kind == gwerr.KindRetryable || kind == gwerr.KindUpstream
}

// fallbackEligible says whether the next target should be tried after err.
func fallbackEligible(err error, codes []int) bool {
	status, kind := statusKind(err)
	if len(codes) == 0 {
		return kind != gwerr.KindBadRequest
	}
	if status != 0 {
		return slices.Contains(codes, status)
	}
	return kind == gwerr.KindRetryable || kind == gwerr.KindUpstream
}
