package credpool

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// Defaults applied to zero Options fields.
const (
	DefaultBaseCooldown = 10 * time.Second
	DefaultMaxCooldown  = 5 * time.Minute
	DefaultAuthCooldown = 5 * time.Minute

	// minCooldown is the floor of a quota cooldown, so a tiny Retry-After
	// cannot turn the pool into a busy loop against a limited key.
	minCooldown = time.Second
)

// Options configure a Pool. Zero values mean the default.
type Options struct {
	BaseCooldown time.Duration    // first cooldown after a 429 with no Retry-After; default 10s
	MaxCooldown  time.Duration    // cap for quota cooldowns, and for a provider's Retry-After; default 5m
	AuthCooldown time.Duration    // cooldown after a 401/403 (KindAuth); default 5m
	Now          func() time.Time // default time.Now; tests inject a fake clock
	Logger       *slog.Logger     // default: discard
	Provider     string           // provider slug, for log lines only
}

func (o Options) withDefaults() Options {
	if o.BaseCooldown <= 0 {
		o.BaseCooldown = DefaultBaseCooldown
	}
	if o.MaxCooldown <= 0 {
		o.MaxCooldown = DefaultMaxCooldown
	}
	if o.AuthCooldown <= 0 {
		o.AuthCooldown = DefaultAuthCooldown
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return o
}

// entry is one credential and its scheduling state.
type entry struct {
	cred         provider.Credential
	current      int       // smooth WRR counter
	coolingUntil time.Time // zero when never cooled
	streak       int       // consecutive quota cooldowns
}

// Pool is a provider.CredentialPool: smooth weighted round-robin over the
// credentials that are not cooling down, with a per-credential cooldown driven
// by Report. It is safe for concurrent use.
type Pool struct {
	opts Options

	mu    sync.Mutex
	creds []*entry
	last  []bool // availability at the previous Pick
	avail []bool // scratch, reused so Pick allocates nothing
}

var _ provider.CredentialPool = (*Pool)(nil)

// New returns a Pool over creds in the given order. A Weight below 1 counts as 1,
// so a stray zero cannot silently starve a credential. The slice is copied.
func New(creds []provider.Credential, o Options) *Pool {
	p := &Pool{
		opts:  o.withDefaults(),
		creds: make([]*entry, len(creds)),
		last:  make([]bool, len(creds)),
		avail: make([]bool, len(creds)),
	}
	for i, c := range creds {
		if c.Weight < 1 {
			c.Weight = 1
		}
		p.creds[i] = &entry{cred: c}
		p.last[i] = true
	}
	return p
}

// Choice pins and reports the credential of one request. It is not safe for
// concurrent use: a request makes its attempts one at a time.
type Choice struct {
	// Pin, when set, is the only credential ID Pick may return.
	Pin string
	// Allow, when set, leaves out every credential it reports false for. Pick
	// returns provider.ErrNoCredentials when none is left.
	Allow func(id string) bool
	// ID is the credential Pick returned last.
	ID string
}

type choiceKey struct{}

// WithChoice returns a context whose Pick calls obey and record c.
func WithChoice(ctx context.Context, c *Choice) context.Context {
	return context.WithValue(ctx, choiceKey{}, c)
}

// ChoiceFrom returns the choice of ctx, or nil when it has none.
func ChoiceFrom(ctx context.Context) *Choice {
	c, _ := ctx.Value(choiceKey{}).(*Choice)
	return c
}

// Pick returns the next credential. It skips credentials that are cooling down.
// It returns provider.ErrNoCredentials only when the pool is empty, and ctx.Err()
// when ctx is already done. When every credential is cooling it returns the one
// whose cooldown ends soonest.
func (p *Pool) Pick(ctx context.Context) (provider.Credential, error) {
	if err := ctx.Err(); err != nil {
		return provider.Credential{}, err
	}
	if len(p.creds) == 0 {
		return provider.Credential{}, provider.ErrNoCredentials
	}
	choice, _ := ctx.Value(choiceKey{}).(*Choice)
	if choice != nil && choice.Pin != "" {
		// A pinned request takes its credential even while it cools: there is no
		// other that can serve it. It does not advance the rotation.
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, e := range p.creds {
			if e.cred.ID == choice.Pin {
				choice.ID = e.cred.ID
				return e.cred, nil
			}
		}
		return provider.Credential{}, provider.ErrNoCredentials
	}
	now := p.opts.Now()

	p.mu.Lock()
	defer p.mu.Unlock()

	allowed := func(e *entry) bool { return choice == nil || choice.Allow == nil || choice.Allow(e.cred.ID) }
	sum, n, changed := 0, 0, false
	for i, e := range p.creds {
		a := !now.Before(e.coolingUntil) && allowed(e)
		p.avail[i] = a
		if a != p.last[i] {
			changed = true
		}
		if a {
			sum += e.cred.Weight
			n++
		}
	}
	if changed {
		for i, e := range p.creds {
			e.current = 0
			p.last[i] = p.avail[i]
		}
	}

	if n == 0 {
		// Fail open: the upstream is the arbiter of its own limits.
		var soonest *entry
		for _, e := range p.creds {
			if allowed(e) && (soonest == nil || e.coolingUntil.Before(soonest.coolingUntil)) {
				soonest = e
			}
		}
		if soonest == nil {
			return provider.Credential{}, provider.ErrNoCredentials
		}
		if choice != nil {
			choice.ID = soonest.cred.ID
		}
		return soonest.cred, nil
	}

	var best *entry
	for i, e := range p.creds {
		if !p.avail[i] {
			continue
		}
		e.current += e.cred.Weight
		if best == nil || e.current > best.current {
			best = e
		}
	}
	best.current -= sum
	if choice != nil {
		choice.ID = best.cred.ID
	}
	return best.cred, nil
}

// Select returns the id of the credential the rotation gives next among those
// allow reports true for. ok is false when there is none.
func (p *Pool) Select(ctx context.Context, allow func(id string) bool) (id string, ok bool) {
	c, err := p.Pick(WithChoice(ctx, &Choice{Allow: allow}))
	return c.ID, err == nil
}

// Report records the outcome of one attempt on the credential with that ID.
// A nil err is a success. KindQuota and KindAuth start a cooldown; every other
// outcome, including context cancellation, leaves the pool unchanged.
func (p *Pool) Report(credentialID string, err error) {
	var ge *gwerr.Error
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		if !errors.As(err, &ge) || (ge.Kind != gwerr.KindQuota && ge.Kind != gwerr.KindAuth) {
			return
		}
	}
	now := p.opts.Now()

	p.mu.Lock()
	idx := slices.IndexFunc(p.creds, func(e *entry) bool { return e.cred.ID == credentialID })
	if idx < 0 {
		p.mu.Unlock()
		return // removed credential; the pool is being replaced
	}
	e := p.creds[idx]
	cooling := now.Before(e.coolingUntil)

	if err == nil {
		// A success from a request that was in flight when the 429 arrived must
		// not undo the ladder, and never shortens a cooldown.
		if !cooling {
			e.streak = 0
		}
		p.mu.Unlock()
		return
	}

	var d time.Duration
	switch ge.Kind {
	case gwerr.KindQuota:
		if !cooling {
			e.streak++
			d = p.quotaCooldown(e.streak, ge.RetryAfter)
		} else if ge.RetryAfter > 0 {
			d = p.clamp(ge.RetryAfter) // extends only if it ends later
		}
	case gwerr.KindAuth:
		if !cooling {
			d = p.opts.AuthCooldown
		}
	}
	if d <= 0 || !now.Add(d).After(e.coolingUntil) {
		p.mu.Unlock()
		return
	}
	e.coolingUntil = now.Add(d)
	id, label, streak := e.cred.ID, e.cred.Label, e.streak
	p.mu.Unlock()

	p.opts.Logger.Warn("credential cooling down",
		"provider", p.opts.Provider,
		"credential_id", id,
		"label", label,
		"kind", string(ge.Kind),
		"cooldown_ms", d.Milliseconds(),
		"streak", streak,
	)
}

// quotaCooldown is the cooldown for the streak-th consecutive 429: Retry-After
// when the provider sent one, otherwise BaseCooldown doubled per step.
func (p *Pool) quotaCooldown(streak int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return p.clamp(retryAfter)
	}
	d := p.opts.BaseCooldown
	for i := 1; i < streak && d < p.opts.MaxCooldown; i++ {
		d *= 2
	}
	return p.clamp(d)
}

func (p *Pool) clamp(d time.Duration) time.Duration {
	return min(max(d, minCooldown), p.opts.MaxCooldown)
}

// State is a point-in-time view of one credential, for tests and the future
// admin status endpoint. It holds no secret.
type State struct {
	ID, Label    string
	Weight       int
	CoolingUntil time.Time // zero when not cooling
	Streak       int       // consecutive quota cooldowns
}

// States returns one State per credential, in pool order.
func (p *Pool) States() []State {
	now := p.opts.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]State, len(p.creds))
	for i, e := range p.creds {
		out[i] = State{ID: e.cred.ID, Label: e.cred.Label, Weight: e.cred.Weight, Streak: e.streak}
		if now.Before(e.coolingUntil) {
			out[i].CoolingUntil = e.coolingUntil
		}
	}
	return out
}
