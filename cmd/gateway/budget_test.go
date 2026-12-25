package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// budgetGateway starts a gateway on st with a real admitter that persists to
// st, wired as in main.go. stop shuts the gateway down first and the admitter
// second, the order main.go's defers produce.
func budgetGateway(t *testing.T, st *sqlite.Store) (addr string, stop func()) {
	t.Helper()
	mgr := snapshot.NewManager(st, nil, snapshot.Options{})
	if err := mgr.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	log, _ := capturedLogger()
	cat, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(t.TempDir(), "gw.db")}, log)
	if err != nil {
		t.Fatal(err)
	}
	pipe := telemetry.New(st, telemetry.Options{})
	pipe.Start(context.Background())
	adm := policy.NewAdmitter(policy.AdmitterOptions{Writer: st})
	adm.Start(context.Background())

	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
		Snapshots: mgr.Holder(),
		Providers: provider.Default(),
		Usage:     pipe,
		Pricing:   cat,
		Admitter:  adm,
	}, admin.Deps{})
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	return g.dataAddr(), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := g.shutdown(ctx); err != nil {
			t.Errorf("gateway shutdown: %v", err)
		}
		if err := adm.Shutdown(ctx); err != nil {
			t.Errorf("admitter shutdown: %v", err)
		}
		if err := pipe.Shutdown(ctx); err != nil {
			t.Errorf("pipeline shutdown: %v", err)
		}
		mgr.Stop()
	}
}

// TestGatewayBudgetPersistsAcrossRestart proves live spend survives a restart:
// gateway 1 serves requests and shuts down (final flush); gateway 2 starts on
// the same store, its first snapshot seeds the ledger with that spend, and a
// limit just above it admits exactly one more request.
func TestGatewayBudgetPersistsAcrossRestart(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)
	ctx := t.Context()
	st, gk, keyID := seedGatewayStore(t, up.URL)
	key := gk.Plaintext.Reveal()

	// Each request is 3 prompt + 1 completion tokens at 1.0/2.0 USD per Mtok:
	// 5000 nano-USD.
	const perRequest, requests = 5000, 3
	if _, err := st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeKey, ScopeID: keyID, Period: store.PeriodMonthly, LimitNanoUSD: 1_000_000_000}); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"ollama/llama3.2","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`

	before := time.Now().UTC()
	addr, stop := budgetGateway(t, st)
	for i := range requests {
		if code, out := postChat(t, addr, key, body); code != http.StatusOK {
			t.Fatalf("gateway 1 request %d: %d %s", i, code, out)
		}
	}
	stop()
	after := time.Now().UTC()

	got, err := st.GetBudget(ctx, store.ScopeKey, keyID, store.PeriodMonthly)
	if err != nil {
		t.Fatal(err)
	}
	if got.SpentNanoUSD != requests*perRequest {
		t.Fatalf("persisted spent = %d, want %d", got.SpentNanoUSD, requests*perRequest)
	}
	nextMonth := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC) }
	if !got.ResetAt.Equal(nextMonth(before)) && !got.ResetAt.Equal(nextMonth(after)) {
		t.Errorf("ResetAt = %v, want the next month boundary %v", got.ResetAt, nextMonth(before))
	}

	// A limit just above the spend: one more request is admitted (soft mode
	// admits while the balance is above zero), the one after is refused.
	if _, err := st.UpsertBudget(ctx, store.Budget{ScopeType: store.ScopeKey, ScopeID: keyID, Period: store.PeriodMonthly, LimitNanoUSD: requests*perRequest + 1}); err != nil {
		t.Fatal(err)
	}
	addr, stop = budgetGateway(t, st)
	defer stop()
	if code, out := postChat(t, addr, key, body); code != http.StatusOK {
		t.Fatalf("gateway 2 first request: %d %s; the restart lost the spend or refused too early", code, out)
	}
	code, out := postChat(t, addr, key, body)
	if code != http.StatusTooManyRequests || !strings.Contains(out, "insufficient_quota") {
		t.Fatalf("gateway 2 second request: %d %s, want 429 insufficient_quota", code, out)
	}
}
