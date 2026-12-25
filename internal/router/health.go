package router

// Health is the circuit-breaker seam. WI-35 supplies the real one.
type Health interface {
	// Allow reports whether l may be tried. False skips the leaf like a denied
	// target.
	Allow(l *Leaf) bool
	// Report is called after every attempt; err == nil is success. Client
	// cancellation is never reported.
	Report(l *Leaf, err error)
}

type nopHealth struct{}

func (nopHealth) Allow(*Leaf) bool    { return true }
func (nopHealth) Report(*Leaf, error) {}
