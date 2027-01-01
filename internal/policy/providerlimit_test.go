package policy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

type providerWriter struct {
	rows []store.ProviderSpend
	err  error
}

func (w *providerWriter) SaveBudgetSpend(context.Context, []store.BudgetSpend) error { return nil }

func (w *providerWriter) SaveProviderSpend(_ context.Context, rows []store.ProviderSpend) error {
	if w.err == nil {
		w.rows = append(w.rows, rows...)
	}
	return w.err
}

// A provider budget is written by the flusher, seeds a restarted gateway and
// starts again at its period's boundary.
func TestProviderBudgetPersistsAndResets(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	limit := &snapshot.Limit{BudgetNanoUSD: 2_000_000, Period: store.PeriodDaily, BudgetEpoch: 7}
	call := ProviderCall{Version: 1, Provider: &snapshot.Provider{ID: "prov_1", Limit: limit, Limited: true},
		Estimate: canonical.Usage{PromptTokens: 1000, TotalTokens: 1000}, Rates: pricing.NewRates(1e9, 1e9)}

	w := &providerWriter{err: errors.New("down")}
	a := NewAdmitter(AdmitterOptions{Now: clock, Writer: w})
	h, err := a.HoldProvider(call, "")
	if err != nil {
		t.Fatal(err)
	}
	h.Settle(1000, 1_500_000)
	h.Settle(1000, 1_500_000) // once only
	if err := a.Flush(t.Context()); err == nil {
		t.Fatal("the failed write was not reported")
	}
	w.err = nil
	if err := a.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	tomorrow := time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC)
	if len(w.rows) != 1 || w.rows[0] != (store.ProviderSpend{ScopeID: "prov_1", Epoch: 7, SpentNanoUSD: 1_500_000, ResetAt: tomorrow}) {
		t.Fatalf("rows = %+v", w.rows)
	}

	// A restart is seeded from the stored spend.
	seeded := *limit
	seeded.SpentNanoUSD, seeded.ResetAt = w.rows[0].SpentNanoUSD, w.rows[0].ResetAt
	call.Provider.Limit = &seeded
	b := NewAdmitter(AdmitterOptions{Now: clock})
	var pe *ProviderLimitError
	if _, err := b.HoldProvider(call, ""); !errors.As(err, &pe) || pe.Kind != ProviderBudget {
		t.Fatalf("after restart: %v", err)
	}
	now = tomorrow
	if u := b.ProviderUsage("prov_1", &seeded); u.SpentNanoUSD != 0 || u.Full != "" {
		t.Errorf("usage after the boundary = %+v", u)
	}
	if _, err := b.HoldProvider(call, ""); err != nil {
		t.Errorf("after the boundary: %v", err)
	}
}
