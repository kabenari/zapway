package snapshot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Holder publishes the current snapshot. Current is a single atomic load and
// shares no lock with builds.
type Holder struct{ cur atomic.Pointer[Snapshot] }

// NewHolder returns a Holder that already holds an empty Snapshot (version 0),
// so request code never nil-checks Current.
func NewHolder() *Holder {
	h := &Holder{}
	h.cur.Store(emptySnapshot())
	return h
}

// Current returns the latest published snapshot. It never returns nil, takes no
// lock and is safe from any goroutine. A caller that holds the result keeps a
// consistent view until it drops it, whatever is published meanwhile.
func (h *Holder) Current() *Snapshot { return h.cur.Load() }

func (h *Holder) publish(s *Snapshot) { h.cur.Store(s) }

// Options configures a Manager. The zero value is usable.
type Options struct {
	// Logger receives lifecycle logs. Default: discard.
	Logger *slog.Logger
	// Now supplies build timestamps. Default time.Now.
	Now func() time.Time
	// BuildTimeout bounds every build, including the first. Default 30s.
	BuildTimeout time.Duration
	// RetryMin is the first wait after a failed rebuild. Default 1s.
	RetryMin time.Duration
	// RetryMax caps the doubling wait between failed rebuilds. Default 30s.
	RetryMax time.Duration
	// After returns a channel that fires after d. Default time.After. Tests
	// inject a fake clock.
	After func(d time.Duration) <-chan time.Time
	// OnPublish, if set, is called after each publish: from the caller of Start
	// for the first snapshot and from the rebuild goroutine afterwards. It must
	// not block.
	OnPublish func(*Snapshot)
}

// Status reports the manager's state for metrics and diagnostics (WI-30).
type Status struct {
	Version   uint64
	BuiltAt   time.Time
	Failures  int   // consecutive failed rebuilds; 0 after a success
	LastError error // nil after a success
}

// Manager owns the rebuild loop and the Holder it publishes to.
type Manager struct {
	src  Source
	dec  Decrypter
	opts Options
	hold *Holder

	mu      sync.Mutex
	started bool
	status  Status
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewManager returns a Manager that reads from src and decrypts credentials
// with dec (nil means "no master key", see Decrypter). Nothing runs until Start.
func NewManager(src Source, dec Decrypter, opts Options) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.BuildTimeout <= 0 {
		opts.BuildTimeout = 30 * time.Second
	}
	if opts.RetryMin <= 0 {
		opts.RetryMin = time.Second
	}
	if opts.RetryMax <= 0 {
		opts.RetryMax = 30 * time.Second
	}
	opts.RetryMax = max(opts.RetryMax, opts.RetryMin)
	if opts.After == nil {
		opts.After = time.After
	}
	return &Manager{src: src, dec: dec, opts: opts, hold: NewHolder()}
}

// Holder returns the holder the manager publishes to.
func (m *Manager) Holder() *Holder { return m.hold }

// Status returns the current state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Start subscribes to store changes, builds and publishes the first snapshot
// (version 1), and launches the rebuild loop. The subscription comes first so
// a write that lands during the first build leaves a pending signal and is
// never lost.
//
// If the first build fails, Start returns the error, the holder stays empty
// and no goroutine is left running. The loop ends when ctx is done, when Stop
// is called, or when the change feed closes.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return errors.New("snapshot: manager already started")
	}
	m.started = true
	m.mu.Unlock()

	cctx, cancel := context.WithCancel(ctx)
	ch := m.src.Changes(cctx)
	snap, err := m.build(cctx, 1)
	if err != nil {
		cancel()
		m.mu.Lock()
		m.started = false
		m.mu.Unlock()
		return fmt.Errorf("snapshot: initial build: %w", err)
	}

	done := make(chan struct{})
	m.mu.Lock()
	m.cancel, m.done = cancel, done
	m.mu.Unlock()

	m.publish(snap)
	go m.loop(cctx, ch, done)
	return nil
}

// Stop ends the rebuild loop and waits for it to exit. The last published
// snapshot stays in the holder. It is idempotent and safe before Start.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

func (m *Manager) build(ctx context.Context, version uint64) (*Snapshot, error) {
	bctx, cancel := context.WithTimeout(ctx, m.opts.BuildTimeout)
	defer cancel()
	return Build(bctx, m.src, m.dec, version, m.opts.Now())
}

func (m *Manager) publish(s *Snapshot) {
	m.hold.publish(s)
	m.mu.Lock()
	m.status = Status{Version: s.Version(), BuiltAt: s.BuiltAt()}
	m.mu.Unlock()

	st := s.Stats()
	m.opts.Logger.Info("snapshot published",
		"snapshot_version", s.Version(),
		"keys", st.Keys, "providers", st.Providers, "models", st.Models,
		"issues", len(s.Issues()),
	)
	for _, is := range s.Issues() {
		m.opts.Logger.Warn("snapshot data issue",
			"snapshot_version", s.Version(), "kind", string(is.Kind),
			"resource", is.Resource, "id", is.ID, "detail", is.Detail,
		)
	}
	if m.opts.OnPublish != nil {
		m.opts.OnPublish(s)
	}
}

// loop rebuilds once per pending change signal. The build is the debounce: the
// signal channel holds at most one pending signal, so writes that land during a
// build cause exactly one follow-up build.
func (m *Manager) loop(ctx context.Context, ch <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ch:
			if !ok {
				if ctx.Err() == nil {
					m.opts.Logger.Warn("snapshot change feed closed; the snapshot will no longer refresh")
				}
				return
			}
		}
		m.rebuildWithRetry(ctx)
	}
}

// rebuildWithRetry rebuilds until it succeeds or ctx ends, waiting
// RetryMin, 2×, 4× … up to RetryMax between failed attempts. A failed rebuild
// keeps the last good snapshot published.
func (m *Manager) rebuildWithRetry(ctx context.Context) {
	delay := m.opts.RetryMin
	for attempt := 1; ; attempt++ {
		snap, err := m.build(ctx, m.hold.Current().Version()+1)
		if err == nil {
			m.publish(snap)
			return
		}
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		m.status.Failures++
		m.status.LastError = err
		m.mu.Unlock()
		m.opts.Logger.Error("snapshot rebuild failed", "error", err, "attempt", attempt, "retry_in", delay)

		select {
		case <-ctx.Done():
			return
		case <-m.opts.After(delay):
		}
		delay = min(delay*2, m.opts.RetryMax)
	}
}
