package headroom

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

const (
	// refreshEvery is how often the commitments are listed.
	refreshEvery = 10 * time.Second
	// usageEvery is how often what is used of an unchanged commitment is read:
	// it sums every minute rollup since the commitment's start.
	usageEvery = time.Minute
)

// Limits reads what is left of a provider's limits. *policy.Admitter
// satisfies it.
type Limits interface {
	ProviderRoom(p *snapshot.Provider) (float64, bool)
}

// Options configure New.
type Options struct {
	Limits Limits           // nil: only headers count
	Store  store.Store      // nil: no commitments
	Now    func() time.Time // default time.Now
	Logger *slog.Logger     // default discard
}

// Tracker answers the router's headroom questions from memory. It is safe for
// concurrent use.
type Tracker struct {
	limits  Limits
	st      store.Store
	now     func() time.Time
	log     *slog.Logger
	headers table
	// live holds the commitments with money left, by provider id, as the last
	// Refresh found them.
	live atomic.Pointer[map[string]live]

	refreshing sync.Mutex // serialises Refresh and guards reads
	reads      map[string]usageRead

	mu     sync.Mutex // guards cancel and done
	cancel context.CancelFunc
	done   chan struct{}
}

type live struct{ starts, ends time.Time }

// usageRead is the last read of one commitment's use.
type usageRead struct {
	updated, at time.Time // the row's UpdatedAt, and when it was read
	used        int64
}

var _ router.Signals = (*Tracker)(nil)

// New returns a Tracker. It starts nothing; Start reads the commitments.
func New(o Options) *Tracker {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Tracker{limits: o.Limits, st: o.Store, now: o.Now, log: o.Logger}
}

// Room implements router.Signals: the lowest of the provider limits' share and
// the reply headers' share.
func (t *Tracker) Room(l *router.Leaf) (room float64, known bool) {
	room = 1
	if t.limits != nil {
		if r, ok := t.limits.ProviderRoom(l.Provider); ok {
			room, known = r, true
		}
	}
	if r, ok := t.headerRoom(l); ok {
		room, known = min(room, r), true
	}
	return room, known
}

// headerRoom is the best share among the provider's keys. A key nothing is
// known about may have all of its room, so the answer is then unknown.
func (t *Tracker) headerRoom(l *router.Leaf) (float64, bool) {
	now := t.now()
	k := entryKey{provider: l.Provider.ID, model: l.Model.UpstreamID}
	if len(l.Provider.Credentials) == 0 {
		return t.headers.room(k, now)
	}
	best := 0.0
	for i := range l.Provider.Credentials {
		k.credential = l.Provider.Credentials[i].ID
		r, ok := t.headers.room(k, now)
		if !ok {
			return 1, false
		}
		best = max(best, r)
	}
	return best, true
}

// Commitment implements router.Signals.
func (t *Tracker) Commitment(providerID string) (time.Time, bool) {
	m := t.live.Load()
	if m == nil {
		return time.Time{}, false
	}
	c, ok := (*m)[providerID]
	now := t.now()
	if !ok || now.Before(c.starts) || !now.Before(c.ends) {
		return time.Time{}, false
	}
	return c.ends, true
}

// Refresh lists the commitments, and reads what is used of each one whose row
// changed or that was last read a minute ago or more. A provider whose usage
// cannot be read keeps what was read before.
func (t *Tracker) Refresh(ctx context.Context) error {
	if t.st == nil {
		return nil
	}
	t.refreshing.Lock()
	defer t.refreshing.Unlock()
	list, err := t.st.ListProviderCommitments(ctx)
	if err != nil {
		return err
	}
	next := make(map[string]live, len(list))
	reads := make(map[string]usageRead, len(list))
	var failed error
	for _, c := range list {
		now := t.now()
		r, ok := t.reads[c.ProviderID]
		if !ok || !r.updated.Equal(c.UpdatedAt) || now.Sub(r.at) >= usageEvery {
			s, err := ReadStatus(ctx, t.st, c, now)
			if err == nil {
				r, ok = usageRead{updated: c.UpdatedAt, at: now, used: s.UsedNanoUSD}, true
			} else {
				failed = err
			}
		}
		if !ok {
			continue
		}
		reads[c.ProviderID] = r
		if r.used < c.AmountNanoUSD {
			next[c.ProviderID] = live{c.StartsAt, c.EndsAt}
		}
	}
	t.reads = reads
	t.live.Store(&next)
	return failed
}

// Start refreshes now and then every 10 seconds, until ctx ends or Stop.
func (t *Tracker) Start(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done != nil || t.st == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	t.cancel, t.done = cancel, done
	go func() {
		defer close(done)
		tick := time.NewTicker(refreshEvery)
		defer tick.Stop()
		for {
			if err := t.Refresh(ctx); err != nil && ctx.Err() == nil {
				t.log.Warn("commitment read failed", "error", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

// Stop ends the loop and waits for it.
func (t *Tracker) Stop() {
	t.mu.Lock()
	cancel, done := t.cancel, t.done
	t.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}
