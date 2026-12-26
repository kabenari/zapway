package admin

import "github.com/zapway/zapway/internal/netguard"

// TestGuard is the loopback-allowing guard, for data planes built by tests.
var TestGuard *netguard.Guard

// Tests talk to fakes on loopback, which the default guard refuses.
func init() {
	g, err := netguard.New("127.0.0.0/8", "::1", "localhost")
	if err != nil {
		panic(err)
	}
	defaultGuard, TestGuard = g, g
}
