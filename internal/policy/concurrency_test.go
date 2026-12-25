package policy

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

const (
	concInput = 800 // input tokens per request
	concOut   = 200 // below StrictMinOutput, so strict can reject but never clamp
	concR     = concInput + concOut
	concL     = 50*concR + 500 // 50.5 reservations
	concN     = 256
	huge      = int64(1) << 50
)

// wave admits n requests at once, one goroutine each, released together on a
// closed channel. Tickets are returned for the caller to settle; nothing
// settles during the wave, so the admitted count is exact.
func wave(h *harness, keys []*snapshot.Key, eff *Effective, n int, observe func()) (tickets []*Ticket, rejected int64) {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		start   = make(chan struct{})
		rejects atomic.Int64
	)
	stop := make(chan struct{})
	var obs sync.WaitGroup
	if observe != nil {
		obs.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					observe()
				}
			}
		})
	}
	for i := range n {
		wg.Go(func() {
			<-start
			tk, err := h.adm.Admit(h.req(keys[i%len(keys)], eff, concInput, concOut))
			if err != nil {
				rejects.Add(1)
				return
			}
			mu.Lock()
			tickets = append(tickets, tk)
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	close(stop)
	obs.Wait()
	return tickets, rejects.Load()
}

func settleAll(tickets []*Ticket, cost int64) {
	var wg sync.WaitGroup
	for _, tk := range tickets {
		wg.Go(func() { tk.Settle(concR, cost) })
	}
	wg.Wait()
}

// TestAdmitConcurrencyBoundsOverspend is the item's core proof (D3): under 256
// concurrent requests, strict mode never lets reserved + settled spend reach
// the limit, and soft mode overshoots by at most one reservation plus the
// estimation error.
func TestAdmitConcurrencyBoundsOverspend(t *testing.T) {
	type shape struct {
		name string
		// budgets installs the limits and returns the keys that send traffic
		// and the entry that carries the bound.
		budgets func(h *harness) (keys []*snapshot.Key, scope store.ScopeType, id string)
	}
	shapes := []shape{
		{"key budget", func(h *harness) ([]*snapshot.Key, store.ScopeType, string) {
			h.f.setBudget(t, store.ScopeKey, h.teamK.ID, store.PeriodMonthly, concL, 0, time.Time{})
			h.f.setBudget(t, store.ScopeTeam, h.f.teamID, store.PeriodMonthly, huge, 0, time.Time{})
			h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodMonthly, huge, 0, time.Time{})
			return []*snapshot.Key{h.teamK}, store.ScopeKey, h.teamK.ID
		}},
		{"org budget shared by two keys", func(h *harness) ([]*snapshot.Key, store.ScopeType, string) {
			h.f.setBudget(t, store.ScopeKey, h.teamK.ID, store.PeriodMonthly, huge, 0, time.Time{})
			h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, huge, 0, time.Time{})
			h.f.setBudget(t, store.ScopeOrg, h.f.orgID, store.PeriodMonthly, concL, 0, time.Time{})
			return []*snapshot.Key{h.teamK, h.soloK}, store.ScopeOrg, h.f.orgID
		}},
	}
	cases := []struct {
		name      string
		eff       *Effective
		actual    int64 // settled cost per request
		wantAdmit int
	}{
		{"strict A=R", strictEff(), concR, (concL - 1) / concR},
		{"strict A=R/2", strictEff(), concR / 2, (concL - 1) / concR},
		{"soft A=R", Merge(), concR, (concL + concR - 1) / concR},
		{"soft A=2R", Merge(), 2 * concR, (concL + concR - 1) / concR},
	}
	for _, sh := range shapes {
		for _, tc := range cases {
			t.Run(sh.name+"/"+tc.name, func(t *testing.T) {
				h := newHarness(t, nil)
				keys, scope, id := sh.budgets(h)
				h.rebuild(t)
				keys = rebind(t, h, keys)

				var maxSeen atomic.Int64
				observe := func() {
					s, ok := h.adm.BudgetState(scope, id, store.PeriodMonthly)
					if ok {
						maxSeen.Store(max(maxSeen.Load(), s.Reserved+s.Spent))
					}
				}
				tickets, rejected := wave(h, keys, tc.eff, concN, observe)
				if len(tickets) != tc.wantAdmit || rejected != int64(concN-tc.wantAdmit) {
					t.Fatalf("admitted %d rejected %d, want %d admitted", len(tickets), rejected, tc.wantAdmit)
				}
				// Concurrent requests saw each other's reservations: reserved
				// plus spent never passed the limit by more than one reservation.
				if got := maxSeen.Load(); got > concL+concR {
					t.Errorf("observed reserved+spent = %d, above L+R = %d", got, concL+concR)
				}

				settleAll(tickets, tc.actual)
				s := h.state(t, scope, id, store.PeriodMonthly)
				if s.Reserved != 0 {
					t.Fatalf("reserved = %d after every ticket settled", s.Reserved)
				}
				n := int64(len(tickets))
				if s.Spent != n*tc.actual {
					t.Fatalf("spent = %d, want %d", s.Spent, n*tc.actual)
				}

				if tc.eff.Enforcement() == EnforceStrict {
					if s.Spent >= concL {
						t.Errorf("strict: spent %d reached the limit %d", s.Spent, int64(concL))
					}
					if tc.actual < concR { // a second wave fits in what the refund freed
						second, _ := wave(h, keys, tc.eff, concN, nil)
						if got := h.state(t, scope, id, store.PeriodMonthly); got.Spent+got.Reserved >= concL {
							t.Errorf("strict second wave: spent+reserved = %d, limit %d", got.Spent+got.Reserved, int64(concL))
						}
						if len(second) == 0 {
							t.Error("strict second wave admitted nothing although settling freed room")
						}
						settleAll(second, tc.actual)
						if got := h.state(t, scope, id, store.PeriodMonthly); got.Spent >= concL {
							t.Errorf("strict: settled spent %d reached the limit", got.Spent)
						}
					}
					return
				}
				// Soft: at most one reservation of admission overshoot plus the
				// excess of actual cost over the reservation, per request.
				bound := int64(concL) + concR + (tc.actual-concR)*n
				if s.Spent > bound {
					t.Errorf("soft: spent %d above bound %d", s.Spent, bound)
				}
				if tc.actual > concR || s.Spent >= concL {
					// A negative balance blocks everything that follows.
					_, err := h.adm.Admit(h.req(keys[0], tc.eff, 1, 1))
					if asQuota(t, err).Kind != QuotaBudget {
						t.Errorf("a negative balance admitted a request: %v", err)
					}
				}
			})
		}
	}
}

// rebind returns the keys as they appear in the harness's current snapshot.
func rebind(t *testing.T, h *harness, keys []*snapshot.Key) []*snapshot.Key {
	t.Helper()
	out := make([]*snapshot.Key, len(keys))
	for i, k := range keys {
		switch k.ID {
		case h.teamK.ID:
			out[i] = h.teamK
		default:
			out[i] = h.soloK
		}
	}
	return out
}

func TestAdmitConcurrentRPMNeverExceedsLimit(t *testing.T) {
	h := newHarness(t, nil)
	eff := limitsEff(100, 0)
	var admitted atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 500 {
		wg.Go(func() {
			<-start
			if _, err := h.adm.Admit(h.req(h.soloK, eff, 1, 1)); err == nil {
				admitted.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := admitted.Load(); got != 100 {
		t.Errorf("admitted %d with a frozen clock, want exactly 100", got)
	}
}

func TestAdmitConcurrentSettleAndRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.f.setBudget(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly, huge, 0, time.Time{})
	h.rebuild(t)
	eff := limitsEff(0, 1_000_000)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			for range 100 {
				tk, err := h.adm.Admit(h.req(h.soloK, eff, 10, 10))
				if err != nil {
					t.Errorf("admit: %v", err)
					return
				}
				if i%2 == 0 {
					tk.Settle(20, 20)
				} else {
					tk.Release()
				}
			}
		})
	}
	wg.Wait()
	s := h.state(t, store.ScopeKey, h.soloK.ID, store.PeriodMonthly)
	if s.Reserved != 0 || s.Spent != 32*100*20 {
		t.Errorf("state = %+v, want reserved 0 and spent %d", s, 32*100*20)
	}
}
