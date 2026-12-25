package policy

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

// fakeWriter records SaveBudgetSpend calls.
type fakeWriter struct {
	mu    sync.Mutex
	calls [][]store.BudgetSpend
	err   error
}

func (w *fakeWriter) SaveBudgetSpend(_ context.Context, rows []store.BudgetSpend) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.calls = append(w.calls, append([]store.BudgetSpend(nil), rows...))
	return nil
}

func (w *fakeWriter) setErr(err error) {
	w.mu.Lock()
	w.err = err
	w.mu.Unlock()
}

func (w *fakeWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.calls)
}

func (w *fakeWriter) last() []store.BudgetSpend {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.calls) == 0 {
		return nil
	}
	return w.calls[len(w.calls)-1]
}

func TestFlushPersistsSpend(t *testing.T) {
	w := &fakeWriter{}
	h := newHarness(t, w)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, 10_000, 0, time.Time{})
	h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodTotal, 10_000, 0, time.Time{})
	h.rebuild(t)
	tk, err := h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	if err != nil {
		t.Fatal(err)
	}
	tk.Settle(100, 100)

	if err := h.adm.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := w.last()
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want both budgets", rows)
	}
	byScope := map[store.ScopeType]store.BudgetSpend{}
	for _, r := range rows {
		byScope[r.ScopeType] = r
	}
	if r := byScope[store.ScopeKey]; r.SpentNanoUSD != 100 || !r.ResetAt.Equal(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)) || r.Period != store.PeriodMonthly || r.ScopeID != h.soloK.ID {
		t.Errorf("key row = %+v", r)
	}
	if r := byScope[store.ScopeOrg]; r.SpentNanoUSD != 100 || !r.ResetAt.IsZero() {
		t.Errorf("org row = %+v (a total budget has no reset)", r)
	}

	n := w.count()
	if err := h.adm.Flush(t.Context()); err != nil || w.count() != n {
		t.Errorf("a flush with nothing dirty wrote again (err %v)", err)
	}
}

func TestFlushFailureKeepsDirty(t *testing.T) {
	w := &fakeWriter{}
	h := newHarness(t, w)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal, 10_000, 0, time.Time{})
	h.rebuild(t)
	tk, _ := h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	tk.Settle(100, 100)

	w.setErr(errors.New("disk on fire"))
	if err := h.adm.Flush(t.Context()); err == nil {
		t.Fatal("Flush hid the writer error")
	}
	if got := h.adm.Stats().FlushErrors; got != 1 {
		t.Errorf("FlushErrors = %d, want 1", got)
	}

	// More spend arrives while the store is down; the retry carries the latest.
	tk, _ = h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	tk.Settle(100, 100)
	w.setErr(nil)
	if err := h.adm.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := w.last(); len(rows) != 1 || rows[0].SpentNanoUSD != 200 {
		t.Errorf("retry rows = %+v, want spent 200", rows)
	}
}

func TestShutdownFlushesFinal(t *testing.T) {
	w := &fakeWriter{}
	h := newHarness(t, w)
	h.adm.interval = time.Hour // only Shutdown may write
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal, 10_000, 0, time.Time{})
	h.rebuild(t)
	h.adm.Start(context.WithoutCancel(t.Context()))
	h.adm.Start(t.Context()) // a second Start is a no-op

	tk, _ := h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	tk.Settle(100, 77)
	if w.count() != 0 {
		t.Fatal("nothing may be written before the flush interval")
	}
	if err := h.adm.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := w.last(); len(rows) != 1 || rows[0].SpentNanoUSD != 77 {
		t.Fatalf("rows = %+v, want the final spend 77", rows)
	}
	select {
	case <-h.adm.done:
	default:
		t.Error("the flusher goroutine is still running after Shutdown")
	}
}

func TestFlusherTicks(t *testing.T) {
	var writes atomic.Int64
	wrote := make(chan struct{}, 1)
	w := writerFunc(func(context.Context, []store.BudgetSpend) error {
		writes.Add(1)
		select {
		case wrote <- struct{}{}:
		default:
		}
		return nil
	})
	h := newHarness(t, w)
	h.adm.interval = 5 * time.Millisecond
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodTotal, 10_000, 0, time.Time{})
	h.rebuild(t)
	h.adm.Start(t.Context())
	tk, _ := h.adm.Admit(h.req(h.soloK, Merge(), 50, 50))
	tk.Settle(100, 5)
	select {
	case <-wrote:
	case <-time.After(10 * time.Second):
		t.Fatal("the background flusher never wrote")
	}
	if err := h.adm.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type writerFunc func(context.Context, []store.BudgetSpend) error

func (f writerFunc) SaveBudgetSpend(ctx context.Context, rows []store.BudgetSpend) error {
	return f(ctx, rows)
}

// TestHotPathAdmitNoDBCall proves Admit, Settle and Release read only memory:
// the store is closed before the traffic starts, and the spend writer sees no
// call until an explicit Flush.
func TestHotPathAdmitNoDBCall(t *testing.T) {
	w := &fakeWriter{}
	h := newHarness(t, w)
	h.f.setBudget(t, store.ScopeKey, h.teamK.ID, store.PeriodMonthly, huge, 0, time.Time{})
	h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodMonthly, huge, 0, time.Time{})
	h.rebuild(t)

	if err := h.f.st.Close(); err != nil {
		t.Fatalf("closing store: %v", err)
	}
	if err := h.f.st.Ping(t.Context()); err == nil {
		t.Fatal("store still answers after Close; the closed-database leg proves nothing")
	}

	eff := limitsEff(0, 1_000_000_000)
	var wg sync.WaitGroup
	for g := range 32 {
		wg.Go(func() {
			for i := range 200 {
				tk, err := h.adm.Admit(h.req(h.teamK, eff, 10, 10))
				if err != nil {
					t.Errorf("Admit: %v", err)
					return
				}
				if (g+i)%2 == 0 {
					tk.Settle(20, 20)
				} else {
					tk.Release()
				}
			}
		})
	}
	wg.Wait()

	if w.count() != 0 {
		t.Errorf("the spend writer was called %d times on the request path", w.count())
	}
	if s := h.state(t, store.ScopeKey, h.teamK.ID, store.PeriodMonthly); s.Reserved != 0 || s.Spent != 20*3200 {
		t.Errorf("state = %+v, want reserved 0 and spent %d", s, 20*3200)
	}
	if err := h.adm.Flush(t.Context()); err != nil || w.count() != 1 {
		t.Errorf("Flush: err %v, writer calls %d, want 1", err, w.count())
	}
}

func BenchmarkAdmitSettle(b *testing.B) {
	f := newBenchFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		tk, err := f.adm.Admit(f.req)
		if err != nil {
			b.Fatal(err)
		}
		tk.Settle(20, 20)
	}
}

func BenchmarkAdmitSettleParallel(b *testing.B) {
	f := newBenchFixture(b)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			tk, err := f.adm.Admit(f.req)
			if err != nil {
				b.Error(err)
				return
			}
			tk.Settle(20, 20)
		}
	})
}

type benchFixture struct {
	adm *Admitter
	req AdmitRequest
}

func newBenchFixture(b *testing.B) benchFixture {
	b.Helper()
	f := newFixture(b)
	f.setBudget(b, store.ScopeKey, f.teamKeyID, store.PeriodMonthly, huge, 0, time.Time{})
	f.setBudget(b, store.ScopeTeam, f.teamID, store.PeriodMonthly, huge, 0, time.Time{})
	f.setBudget(b, store.ScopeOrg, f.orgID, store.PeriodMonthly, huge, 0, time.Time{})
	snap := f.build(b)
	k := key(b, snap, f.teamKeyHash)
	adm := NewAdmitter(AdmitterOptions{})
	eff := limitsEff(1_000_000_000, 1_000_000_000)
	return benchFixture{adm: adm, req: AdmitRequest{Snap: snap, Key: k, Eff: eff, Rates: []pricing.Rates{onePerToken}, InputTokens: 10, RequestedOutput: 10}}
}
