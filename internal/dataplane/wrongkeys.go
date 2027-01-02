package dataplane

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/clientaddr"
	"github.com/zapway/zapway/internal/snapshot"
)

// Wrong keys (WI-81). A right key is looked up first and is never counted or
// delayed. A wrong one is counted by source address, in memory; past
// wrongKeyLimit a minute the answer is slowed and becomes a 429.
const (
	wrongKeyLimit     = 20
	wrongKeyDelay     = time.Second
	wrongKeyWaiting   = 256 // answers being slowed at once
	wrongKeyAddresses = 10_000
)

// WrongKeys counts refused keys by source address. It is safe for concurrent
// use.
type WrongKeys struct {
	now   func() time.Time
	sleep func(context.Context, time.Duration)
	total atomic.Int64
	slots chan struct{}

	mu    sync.Mutex
	m     map[string]*wrongKeyCount
	swept time.Time
}

type wrongKeyCount struct {
	minute, hour  time.Time // window starts
	perMin, perHr int
}

// SourceCount is how many wrong keys one address (an IPv6 /64) sent in its
// current hour.
type SourceCount struct {
	Address string
	Count   int
}

func newWrongKeys(now func() time.Time) *WrongKeys {
	return &WrongKeys{now: now, m: map[string]*wrongKeyCount{}, slots: make(chan struct{}, wrongKeyWaiting),
		sleep: func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
			case <-ctx.Done():
			}
		}}
}

// Total is every wrong key since start.
func (k *WrongKeys) Total() int64 { return k.total.Load() }

// Sources returns the addresses with at least min wrong keys in the last hour,
// most first.
func (k *WrongKeys) Sources(min int) []SourceCount {
	now := k.now()
	k.mu.Lock()
	var out []SourceCount
	for addr, c := range k.m {
		if c.perHr >= min && now.Sub(c.hour) < time.Hour {
			out = append(out, SourceCount{addr, c.perHr})
		}
	}
	k.mu.Unlock()
	slices.SortFunc(out, func(a, b SourceCount) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Address, b.Address)
	})
	return out
}

// add counts one wrong key and reports whether the address is over the limit.
func (k *WrongKeys) add(ip string) bool {
	k.total.Add(1)
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		if p, err := a.WithZone("").Prefix(64); err == nil {
			ip = p.String()
		}
	}
	now := k.now()
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.m[ip]
	if c == nil {
		if len(k.m) >= wrongKeyAddresses {
			// At most one sweep a second, so a flood cannot make each request
			// walk the table.
			if now.Sub(k.swept) >= time.Second {
				k.swept = now
				for a, v := range k.m {
					if now.Sub(v.minute) >= time.Minute && v.perHr < wrongKeyLimit {
						delete(k.m, a)
					} else if now.Sub(v.hour) >= time.Hour {
						delete(k.m, a)
					}
				}
			}
			if len(k.m) >= wrongKeyAddresses {
				return false
			}
		}
		c = &wrongKeyCount{}
		k.m[ip] = c
	}
	if now.Sub(c.minute) >= time.Minute {
		c.minute, c.perMin = now, 0
	}
	if now.Sub(c.hour) >= time.Hour {
		c.hour, c.perHr = now, 0
	}
	c.perMin++
	c.perHr++
	return c.perMin > wrongKeyLimit
}

var errTooManyWrongKeys = apiError{Status: http.StatusTooManyRequests, Type: typeRateLimit, Code: "too_many_wrong_keys",
	Message: "Too many requests with a wrong API key from this address.", RetryAfter: time.Minute}

var errSourceNotAllowed = apiError{Status: http.StatusForbidden, Type: typePermission, Code: "source_not_allowed",
	Message: "This API key may not be used from your address."}

// sentKey reports whether the request presented a credential at all.
func sentKey(h http.Header) bool { return h.Get("Authorization") != "" || h.Get("X-Api-Key") != "" }

// refuseKey answers a request whose key was not accepted.
func (h *chatHandler) refuseKey(w http.ResponseWriter, r *http.Request, surface canonical.Surface) {
	if sentKey(r.Header) && h.wrongKeys.add(h.opts.Proxies.IP(r)) {
		select {
		case h.wrongKeys.slots <- struct{}{}:
			h.wrongKeys.sleep(r.Context(), wrongKeyDelay)
			<-h.wrongKeys.slots
		default:
		}
		writeErrorFor(w, surface, errTooManyWrongKeys)
		return
	}
	writeUnauthorized(w, surface)
}

// sourceAllowed reports whether the key may be used from the caller's address.
func (h *chatHandler) sourceAllowed(r *http.Request, key *snapshot.Key) bool {
	return len(key.AllowedSources) == 0 || clientaddr.Contains(key.AllowedSources, h.opts.Proxies.IP(r))
}
