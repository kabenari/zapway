package auth

import (
	"net/netip"
	"sync"
	"time"
)

const (
	defaultMaxFailures = 10
	defaultMaxPerAddr  = 30
	defaultAccountFree = 10
	defaultDelay       = time.Second
	defaultMaxDelay    = 5 * time.Second
	defaultWindow      = 15 * time.Minute
	defaultMaxEntries  = 10_000
)

// ThrottleOptions tunes Throttle. Zero values mean the default.
type ThrottleOptions struct {
	MaxFailures int           // failures per address and account before refusing; default 10
	MaxPerAddr  int           // failures per address before refusing; default 30
	AccountFree int           // failures per account before slowing; default 10
	Delay       time.Duration // first account delay, doubled per failure; default 1s
	MaxDelay    time.Duration // longest account delay; default 5s
	Window      time.Duration // fixed window opened by the first failure; default 15m
	MaxEntries  int           // tracked keys per table; default 10_000
	Now         func() time.Time
}

// Verdict is what to do with one password attempt.
type Verdict struct {
	Blocked    bool          // refuse without checking the password
	RetryAfter time.Duration // when Blocked, the time until the window ends
	Delay      time.Duration // wait this long before checking the password
}

// Throttle limits password guessing. An address is refused after too many
// failures; an account is only ever slowed, so that nobody can shut its owner
// out. It is safe for concurrent use and starts no goroutines.
type Throttle struct {
	o ThrottleOptions

	mu                   sync.Mutex
	pair, addr, accounts counters
}

// NewThrottle returns an empty Throttle.
func NewThrottle(o ThrottleOptions) *Throttle {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&o.MaxFailures, defaultMaxFailures)
	def(&o.MaxPerAddr, defaultMaxPerAddr)
	def(&o.AccountFree, defaultAccountFree)
	def(&o.MaxEntries, defaultMaxEntries)
	if o.Delay <= 0 {
		o.Delay = defaultDelay
	}
	if o.MaxDelay <= 0 {
		o.MaxDelay = defaultMaxDelay
	}
	if o.Window <= 0 {
		o.Window = defaultWindow
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	table := func(active int) counters {
		return counters{m: map[string]counter{}, max: o.MaxEntries, window: o.Window, active: active}
	}
	return &Throttle{o: o, pair: table(o.MaxFailures), addr: table(o.MaxPerAddr), accounts: table(o.AccountFree + 1)}
}

// Attempt counts one password attempt from addr against account and says what
// to do with it. It counts before the password is known to be wrong, so that
// parallel requests cannot all pass; call Success when the password was right.
// A refused attempt is not counted.
func (t *Throttle) Attempt(addr, account string) Verdict {
	now := t.o.Now()
	addr = addrKey(addr)
	pair := addr + "|" + account
	t.mu.Lock()
	defer t.mu.Unlock()
	var retry time.Duration
	if c := t.pair.get(pair, now); c.n >= t.o.MaxFailures {
		retry = c.until.Sub(now)
	}
	if c := t.addr.get(addr, now); c.n >= t.o.MaxPerAddr {
		retry = max(retry, c.until.Sub(now))
	}
	if retry > 0 {
		return Verdict{Blocked: true, RetryAfter: retry}
	}
	t.pair.add(pair, now)
	t.addr.add(addr, now)
	n, tracked := t.accounts.add(account, now)
	if !tracked {
		// The table is full of accounts under attack: slow, never refuse.
		return Verdict{Delay: t.o.MaxDelay}
	}
	return Verdict{Delay: t.delay(n)}
}

// Success takes back the attempt that turned out to be the right password.
func (t *Throttle) Success(addr, account string) {
	addr = addrKey(addr)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.pair.m, addr+"|"+account)
	t.addr.refund(addr)
	t.accounts.refund(account)
}

// Len returns the size of the largest table.
func (t *Throttle) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return max(len(t.pair.m), len(t.addr.m), len(t.accounts.m))
}

func (t *Throttle) delay(n int) time.Duration {
	over := n - t.o.AccountFree
	if over <= 0 {
		return 0
	}
	d := t.o.Delay
	for i := 1; i < over && d < t.o.MaxDelay; i++ {
		d *= 2
	}
	return min(d, t.o.MaxDelay)
}

// addrKey groups IPv6 addresses by /64, which is what one client usually gets.
func addrKey(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil || !ip.Is6() || ip.Is4In6() {
		return addr
	}
	p, err := ip.WithZone("").Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

type counter struct {
	n     int
	until time.Time // window end
}

// counters is one bounded table. An entry with n >= active is refusing or
// slowing someone and is never dropped before its window ends.
type counters struct {
	m      map[string]counter
	max    int
	window time.Duration
	active int
}

// get returns the live entry for k, or the zero counter.
func (c *counters) get(k string, now time.Time) counter {
	v, ok := c.m[k]
	if ok && !now.Before(v.until) {
		delete(c.m, k)
		return counter{}
	}
	return v
}

// add counts one for k and returns the new count. It reports false when k is
// new and the table is full of active entries.
func (c *counters) add(k string, now time.Time) (int, bool) {
	v := c.get(k, now)
	if v.n == 0 {
		if len(c.m) >= c.max && !c.evict(now) {
			return 0, false
		}
		v.until = now.Add(c.window)
	}
	v.n++
	c.m[k] = v
	return v.n, true
}

// evict drops the expired entries, or else the lowest inactive one.
func (c *counters) evict(now time.Time) bool {
	lowest, low := "", c.active
	for k, v := range c.m {
		switch {
		case !now.Before(v.until):
			delete(c.m, k)
		case v.n < low:
			lowest, low = k, v.n
		}
	}
	if len(c.m) >= c.max && low < c.active {
		delete(c.m, lowest)
	}
	return len(c.m) < c.max
}

func (c *counters) refund(k string) {
	v, ok := c.m[k]
	if !ok {
		return
	}
	if v.n--; v.n <= 0 {
		delete(c.m, k)
		return
	}
	c.m[k] = v
}
