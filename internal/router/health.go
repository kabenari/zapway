package router

// Health is the circuit-breaker seam. Breaker is the real one.
type Health interface {
	// Allow reports whether l may be tried. False skips the leaf like a denied
	// target.
	// It must have no side effect: groups use it to filter their targets.
	Allow(l *Leaf) bool
	// Admit is called once before the first try of l. False skips the leaf; it
	// is where a half-open circuit hands out its one probe.
	Admit(l *Leaf) bool
	// Report is called after every attempt; err == nil is success. Client
	// cancellation is never reported.
	Report(l *Leaf, err error)
}

type nopHealth struct{}

func (nopHealth) Allow(*Leaf) bool    { return true }
func (nopHealth) Admit(*Leaf) bool    { return true }
func (nopHealth) Report(*Leaf, error) {}
