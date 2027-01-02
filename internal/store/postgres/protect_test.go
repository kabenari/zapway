package postgres

import (
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
)

// The emergency stop reaches a replica that did not write it.
func TestStopReachesEveryReplica(t *testing.T) {
	dsn := pgtest.DSN(t)
	a, b := open(t, Options{DSN: dsn}), open(t, Options{DSN: dsn})
	var managers []*snapshot.Manager
	for _, st := range []*Store{a, b} {
		m := snapshot.NewManager(st, nil, snapshot.Options{})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Stop)
		managers = append(managers, m)
	}
	both := func(stopped bool) {
		t.Helper()
		deadline := time.Now().Add(wait)
		for _, m := range managers {
			for m.Holder().Current().TrafficStopped() != stopped {
				if time.Now().After(deadline) {
					t.Fatalf("a replica has stopped = %v, want %v", !stopped, stopped)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
	both(false)
	if err := a.SetTrafficStopped(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	both(true)
	if err := b.SetTrafficStopped(t.Context(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	both(false)
}
