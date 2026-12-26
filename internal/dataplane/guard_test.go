package dataplane

import "github.com/zapway/zapway/internal/netguard"

// Tests talk to fakes on loopback, which the default guard refuses.
func init() {
	g, err := netguard.New("127.0.0.0/8", "::1", "localhost")
	if err != nil {
		panic(err)
	}
	defaultGuard = g
}
