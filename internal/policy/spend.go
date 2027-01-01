package policy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zapway/zapway/internal/store"
)

// SpendWriter persists live spend. every store.Store satisfies it through
// store.Budgets.
type SpendWriter interface {
	SaveBudgetSpend(ctx context.Context, rows []store.BudgetSpend) error
}

// Start launches the flusher, which writes dirty budgets every FlushInterval.
// It ends when ctx is done or Shutdown is called. A second Start is a no-op.
// There is no queue to fill: the work is the set of dirty budgets, at most the
// number of budgets.
func (a *Admitter) Start(ctx context.Context) {
	a.runMu.Lock()
	defer a.runMu.Unlock()
	if a.done != nil || a.writer == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	a.cancel, a.done = cancel, done
	go func() {
		defer close(done)
		tick := time.NewTicker(a.interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// A failure is logged and counted inside Flush; the rows stay
				// dirty and the next tick retries.
				_ = a.Flush(ctx)
			}
		}
	}()
}

// Flush writes every dirty entry now. The write carries absolute spent and
// reset values, so it is idempotent. On error the rows are marked dirty again
// and the next Flush retries with the latest values.
func (a *Admitter) Flush(ctx context.Context) error {
	if a.writer == nil {
		return nil
	}
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	return errors.Join(a.flushBudgets(ctx), a.flushProviders(ctx))
}

// flushBudgets writes the dirty budgets. The caller holds flushMu.
func (a *Admitter) flushBudgets(ctx context.Context) error {

	a.led.mu.Lock()
	var rows []store.BudgetSpend
	for _, es := range a.led.byScope {
		for _, e := range es {
			if e.dirty {
				e.dirty = false
				rows = append(rows, store.BudgetSpend{ScopeType: e.scope, ScopeID: e.id, Period: e.period, SpentNanoUSD: e.spent, ResetAt: e.resetAt})
			}
		}
	}
	a.led.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}

	if err := a.writer.SaveBudgetSpend(ctx, rows); err != nil {
		a.led.mu.Lock()
		for _, r := range rows {
			for _, e := range a.led.byScope[ledgerKey{r.ScopeType, r.ScopeID}] {
				if e.period == r.Period {
					e.dirty = true
				}
			}
		}
		a.led.mu.Unlock()
		a.flushErrors.Add(1)
		a.log.Warn("budget spend flush failed", "error", err.Error(), "budgets", len(rows))
		return fmt.Errorf("flush budget spend: %w", err)
	}
	return nil
}

// Shutdown stops the flusher, waits for it, and runs a final Flush. Call it
// after the data plane has drained so the final flush sees every settle.
func (a *Admitter) Shutdown(ctx context.Context) error {
	a.runMu.Lock()
	cancel, done := a.cancel, a.done
	a.runMu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return a.Flush(ctx)
}
