package dataplane

import (
	"sync/atomic"

	"github.com/zapway/zapway/internal/telemetry"
)

// CallCounter counts the finished requests of the keys that have a trigger on
// calls (WI-70). Counting is an atomic add: a request never waits for it and no
// database is touched. The gateway's own calls (playground, benchmarks,
// skills) and requests a limit turned away do not count.
type CallCounter struct {
	watched atomic.Pointer[map[string]*atomic.Int64]
}

// Sink counts every event on its way to next.
func (c *CallCounter) Sink(next telemetry.Sink) telemetry.Sink { return countingSink{c, next} }

type countingSink struct {
	c    *CallCounter
	next telemetry.Sink
}

// Emit implements telemetry.Sink.
func (s countingSink) Emit(ev telemetry.Event) {
	if m := s.c.watched.Load(); m != nil && !ev.LimitRejected {
		if source := ev.Tags[TagSource]; source == "" || source == SourceJob {
			if n := (*m)[ev.KeyID]; n != nil {
				n.Add(1)
			}
		}
	}
	s.next.Emit(ev)
}

// Watch sets the keys counted. A key already counted keeps its count.
func (c *CallCounter) Watch(keys []string) {
	var old map[string]*atomic.Int64
	if p := c.watched.Load(); p != nil {
		old = *p
	}
	m := make(map[string]*atomic.Int64, len(keys))
	for _, k := range keys {
		if m[k] = old[k]; m[k] == nil {
			m[k] = new(atomic.Int64)
		}
	}
	c.watched.Store(&m)
}

// Take returns the calls counted since the last Take.
func (c *CallCounter) Take() map[string]int64 {
	out := map[string]int64{}
	if p := c.watched.Load(); p != nil {
		for k, n := range *p {
			if v := n.Swap(0); v > 0 {
				out[k] = v
			}
		}
	}
	return out
}
