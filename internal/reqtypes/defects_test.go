package reqtypes

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// panicky panics, with the text in the panic value, on a call that holds boom.
type panicky struct {
	*dataplane.Gateway
	called chan struct{}
}

func (p panicky) DecideAsKey(ctx context.Context, keyID string, body []byte) (int, []byte, telemetry.Event, bool, error) {
	if p.called != nil {
		defer func() { p.called <- struct{}{} }()
	}
	if strings.Contains(string(body), "boom") {
		panic(string(body))
	}
	return p.Gateway.DecideAsKey(ctx, keyID, body)
}

func TestWorkerSurvivesAPanic(t *testing.T) {
	e := newTestEnv(t)
	// More panics than workers, so a worker that ended would be missed.
	const bad = workers + 1
	for range bad {
		e.send(chat("boom " + canary))
	}
	e.send(chat("hello"))
	e.waitQueued(bad + 1)
	called := make(chan struct{}, bad+1)
	e.w.SetGateway(panicky{e.gw, called})
	e.w.Start(t.Context())
	for range bad + 1 {
		select {
		case <-called:
		case <-time.After(10 * time.Second):
			t.Fatal("the workers stopped")
		}
	}
	e.w.Stop()
	if got := e.labels(); len(got) != 1 || got[0].Status != store.LabelLabelled {
		t.Errorf("rows = %+v", got)
	}
	if n := e.w.queued.Load(); n != 0 {
		t.Errorf("queued bytes = %d", n)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "the worker panicked") || !strings.Contains(logs, e.keyID) || strings.Contains(logs, canary) {
		t.Errorf("logs = %s", logs)
	}
}

func TestAccuracySurvivesAPanic(t *testing.T) {
	e := newTestEnv(t)
	e.w.SetGateway(panicky{Gateway: e.gw})
	got := e.w.Accuracy(t.Context(), e.settings, []Row{
		{Text: "boom " + canary, Difficulty: "simple", Kind: "chat"},
		{Text: "hello", Difficulty: "simple", Kind: "chat"},
	})
	if got.Run != 2 || got.Unanswered != 1 || got.Private != 0 {
		t.Errorf("accuracy = %+v", got)
	}
	if strings.Contains(e.logs.String(), canary) {
		t.Errorf("logs = %s", e.logs.String())
	}
}

func TestTimedOutCallKeepsItsReservation(t *testing.T) {
	e := newTestEnv(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // before the fake server closes
	e.d.set(func() { e.d.release = release })
	e.w.timeout = 100 * time.Millisecond
	for range 5 {
		e.send(chat("hello"))
	}
	e.waitQueued(5)

	e.w.handle(t.Context(), <-e.w.queue)
	one := e.spent()
	if one == 0 {
		t.Fatal("the reservation was given back")
	}
	if r := e.labels(); len(r) != 1 || r[0].Status != store.LabelFailed || r[0].LabelCostNanoUSD != 0 {
		t.Fatalf("rows = %+v", r)
	}
	e.settings.DailyCapNanoUSD = 2*one + one/2
	e.reload()
	e.drain()
	if got := e.spent(); got != 2*one {
		t.Errorf("spent = %d, want %d", got, 2*one)
	}
	if n := len(e.d.calls()); n != 2 {
		t.Errorf("calls = %d, want 2 before the cap", n)
	}
}
