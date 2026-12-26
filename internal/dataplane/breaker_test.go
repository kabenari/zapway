package dataplane

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// The done-when of WI-35: a failing target opens, then probes back in.
func TestBreakerFailingTargetOpensThenProbesBackIn(t *testing.T) {
	clock := newStepClock()
	e, _ := newChatEnv(t, okChat, envOpts{now: clock.Now})
	var down atomic.Bool
	down.Store(true)
	up := e.addUpstream("up1", func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			failWith(503)(w, r)
			return
		}
		okChat(w, r)
	})
	srv := e.server()
	call := func(want int, calls int32) {
		t.Helper()
		resp := e.do(srv, chatBody("up1/m", ""))
		body := readAll(t, resp.Body)
		if resp.StatusCode != want || up.calls.Load() != calls {
			t.Fatalf("status %d calls %d, want %d and %d: %s", resp.StatusCode, up.calls.Load(), want, calls, body)
		}
	}

	for i := range 5 {
		call(502, int32(i+1)) // the upstream's failure
	}
	call(503, 5) // open: the target is not called

	clock.Advance(30 * time.Second)
	call(502, 6) // a failed probe
	call(503, 6) // still open

	clock.Advance(30 * time.Second)
	down.Store(false)
	call(200, 7) // the probe succeeds
	call(200, 8) // closed again
}
