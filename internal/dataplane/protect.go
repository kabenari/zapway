package dataplane

import (
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
)

// Auto-protect and the emergency stop (WI-82). The request path reads the
// snapshot and, with auto-protect on, notes the caller network in memory.

var errTrafficStopped = apiError{Status: http.StatusServiceUnavailable, Type: typeAPI, Code: "traffic_stopped",
	Message: "An administrator has stopped all model traffic through this gateway."}

var errKeyPaused = apiError{Status: http.StatusForbidden, Type: typePermission, Code: "key_paused",
	Message: "This API key is paused because its use looked stolen. An administrator can resume it."}

// blocked returns why this key may not call a model now, or nil.
func blocked(snap *snapshot.Snapshot, key *snapshot.Key) *apiError {
	switch {
	case snap.TrafficStopped():
		return &errTrafficStopped
	case key != nil && key.Paused:
		return &errKeyPaused
	}
	return nil
}

const (
	maxSeenAddresses = 20_000
	addressResight   = time.Hour // how often a known one is noted again
)

// SeenAddress is a network a key called from.
type SeenAddress struct {
	KeyID, Network string
	At             time.Time
}

// Addresses collects which networks each key calls from. It is safe for
// concurrent use.
type Addresses struct {
	now  func() time.Time
	seen sync.Map // addressKey -> struct{}
	n    atomic.Int64

	mu      sync.Mutex
	pending []SeenAddress
	cleared time.Time
}

type addressKey struct{ key, network string }

// network is the /24 or /64 ip belongs to, or "".
func network(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	a = a.Unmap().WithZone("")
	bits := 64
	if a.Is4() {
		bits = 24
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.String()
}

func (s *Addresses) record(keyID, ip string) {
	k := addressKey{keyID, network(ip)}
	if k.network == "" {
		return
	}
	if _, ok := s.seen.Load(k); ok || s.n.Load() >= maxSeenAddresses {
		return
	}
	if _, loaded := s.seen.LoadOrStore(k, struct{}{}); loaded {
		return
	}
	s.n.Add(1)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = append(s.pending, SeenAddress{KeyID: k.key, Network: k.network, At: now})
}

// Drain returns what was noted since the last call.
func (s *Addresses) Drain() []SeenAddress {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.pending
	s.pending = nil
	if now.Sub(s.cleared) >= addressResight {
		s.cleared = now
		s.seen.Clear()
		s.n.Store(0)
	}
	return out
}

// BlockedError is a playground run refused by the stop or a pause.
type BlockedError struct {
	Status        int
	Code, Message string
}

func (e *BlockedError) Error() string { return "dataplane: " + e.Code }

// Addresses are the caller networks noted for auto-protect.
func (g *Gateway) Addresses() *Addresses { return g.chat.addresses }

// Snapshot is the config the data plane is serving from.
func (g *Gateway) Snapshot() *snapshot.Snapshot { return g.chat.snaps.Current() }

// ModelPrice is the price of a provider/model name for the key's org; false
// when the model is not set up or has no price.
func (g *Gateway) ModelPrice(keyID, model string) (pricing.Rates, bool) {
	snap := g.chat.snaps.Current()
	key, ok := snap.KeyByID(keyID)
	if !ok {
		return pricing.Rates{}, false
	}
	m, p, ok := snap.Model(key.OrgID, model)
	if !ok {
		return pricing.Rates{}, false
	}
	rates, _ := g.chat.pricing.Resolve(p.Type, m.UpstreamID, m.Pricing)
	return rates, rates.Priced()
}
