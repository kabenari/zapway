package auth

import (
	"sync"
	"time"
)

const (
	defaultMaxFailures = 10
	defaultWindow      = 15 * time.Minute
	defaultMaxEntries  = 10_000
)

// ThrottleOptions tunes Throttle. Zero values mean the default.
type ThrottleOptions struct {
	MaxFailures int           // failures allowed per window; default 10
	Window      time.Duration // fixed window opened by the first failure; default 15m
	MaxEntries  int           // tracked keys; default 10_000
	Now         func() time.Time
}

type failure struct {
	count int
	until time.Time // window end
}

// Throttle limits login failures per key. It is safe for concurrent use and
// starts no goroutines. At MaxEntries it prunes expired entries and, if still
// full, clears everything (fail-open, so memory stays bounded).
type Throttle struct {
	o  ThrottleOptions
	mu sync.Mutex
	m  map[string]failure
}

// NewThrottle returns an empty Throttle.
func NewThrottle(o ThrottleOptions) *Throttle {
	if o.MaxFailures <= 0 {
		o.MaxFailures = defaultMaxFailures
	}
	if o.Window <= 0 {
		o.Window = defaultWindow
	}
	if o.MaxEntries <= 0 {
		o.MaxEntries = defaultMaxEntries
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Throttle{o: o, m: map[string]failure{}}
}

// Allow reports whether key may attempt a login. When blocked, retryAfter is
// the time until the window ends.
func (t *Throttle) Allow(key string) (ok bool, retryAfter time.Duration) {
	now := t.o.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	f, found := t.m[key]
	if !found {
		return true, 0
	}
	if !now.Before(f.until) {
		delete(t.m, key)
		return true, 0
	}
	if f.count >= t.o.MaxFailures {
		return false, f.until.Sub(now)
	}
	return true, 0
}

// Failure records one failed attempt for key.
func (t *Throttle) Failure(key string) {
	now := t.o.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	f, found := t.m[key]
	if found && !now.Before(f.until) {
		found = false
	}
	if !found {
		if len(t.m) >= t.o.MaxEntries {
			for k, v := range t.m {
				if !now.Before(v.until) {
					delete(t.m, k)
				}
			}
			if len(t.m) >= t.o.MaxEntries {
				clear(t.m)
			}
		}
		f = failure{until: now.Add(t.o.Window)}
	}
	f.count++
	t.m[key] = f
}

// Success clears key.
func (t *Throttle) Success(key string) {
	t.mu.Lock()
	delete(t.m, key)
	t.mu.Unlock()
}

// Len returns the number of tracked keys.
func (t *Throttle) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.m)
}
