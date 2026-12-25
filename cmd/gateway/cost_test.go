package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// postChatHeader is postChat that also returns the response headers.
func postChatHeader(t *testing.T, addr, key, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, resp.Header, sb.String()
}

// TestGatewayCostInRollups is the "cost shows in rollups" proof: a non-stream
// and a stream request, each 3 prompt and 1 completion token at 1.0/2.0 USD per
// Mtok, land as cost_nanousd 2 x 5000 in the real rollup row.
func TestGatewayCostInRollups(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)

	ctx := t.Context()
	st, gk, keyID := seedGatewayStore(t, up.URL)
	mgr := snapshot.NewManager(st, nil, snapshot.Options{})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Stop)

	log, _ := capturedLogger()
	cat, err := loadPricingFrom([]byte(testCatalogueV1), config{DBPath: filepath.Join(t.TempDir(), "gw.db")}, log)
	if err != nil {
		t.Fatal(err)
	}

	pipe := telemetry.New(st, telemetry.Options{})
	pipe.Start(context.Background())
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
		Snapshots: mgr.Holder(),
		Providers: provider.Default(),
		Usage:     pipe,
		Pricing:   cat,
	}, admin.Deps{})
	if err := g.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	key := gk.Plaintext.Reveal()
	const reqBody = `{"model":"ollama/llama3.2","messages":[{"role":"user","content":"hi"}]`
	code, hdr, body := postChatHeader(t, g.dataAddr(), key, reqBody+`}`)
	if code != 200 {
		t.Fatalf("non-stream = %d %s", code, body)
	}
	if got := hdr.Get("x-gw-cost"); got != "0.000005000" {
		t.Errorf("x-gw-cost = %q, want 0.000005000", got)
	}
	if code, hdr, body := postChatHeader(t, g.dataAddr(), key, reqBody+`,"stream":true}`); code != 200 {
		t.Fatalf("stream = %d %s", code, body)
	} else if hdr.Get("x-gw-cost") != "" {
		t.Errorf("stream response has x-gw-cost %q, want none", hdr.Get("x-gw-cost"))
	}
	if code, _ := postChat(t, g.dataAddr(), "bad-key", reqBody+`}`); code != http.StatusUnauthorized {
		t.Fatalf("bad key = %d, want 401", code)
	}

	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := g.shutdown(sctx); err != nil {
		t.Fatalf("gateway shutdown: %v", err)
	}
	if err := pipe.Shutdown(sctx); err != nil {
		t.Fatalf("pipeline shutdown: %v", err)
	}

	rows, err := st.ListUsageRollups(ctx, store.RollupFilter{Granularity: store.GranularityMinute})
	if err != nil {
		t.Fatal(err)
	}
	var ok, denied *store.UsageRollup
	for i, r := range rows {
		switch {
		case r.KeyID == keyID && r.Provider == "ollama" && r.Status == 200 && r.Tag == "":
			ok = &rows[i]
		case r.KeyID == "" && r.Status == http.StatusUnauthorized && r.Tag == "":
			denied = &rows[i]
		}
	}
	if ok == nil {
		t.Fatalf("no minute row for the key and provider with status 200 in %+v", rows)
	}
	if ok.Requests != 2 || ok.CostNanoUSD != 10_000 {
		t.Errorf("row = requests %d, cost_nanousd %d, want 2 requests and 10000", ok.Requests, ok.CostNanoUSD)
	}
	if denied == nil || denied.CostNanoUSD != 0 {
		t.Errorf("401 row = %+v, want cost 0", denied)
	}
}

// TestGatewayOverridesSurviveUpgrade is the "overrides survive upgrade" proof.
// The same database and the same override file serve two "releases", whose
// embedded catalogues differ. The operator's output price and the per-model DB
// override hold; the catalogue's input price moves.
func TestGatewayOverridesSurviveUpgrade(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(fakeOpenAI))
	t.Cleanup(up.Close)

	ctx := t.Context()
	st, gk, _ := seedGatewayStore(t, up.URL)
	orgs, err := st.ListOrgs(ctx)
	if err != nil || len(orgs) != 1 {
		t.Fatalf("orgs = %v, %v", orgs, err)
	}
	provs, err := st.ListProviders(ctx, orgs[0].ID)
	if err != nil || len(provs) != 1 {
		t.Fatalf("providers = %v, %v", provs, err)
	}
	if _, err := st.CreateModel(ctx, store.Model{
		ProviderID: provs[0].ID, Name: "pinned", UpstreamID: "pinned", Enabled: true,
		PricingOverride: json.RawMessage(`{"input_per_mtok":4,"output_per_mtok":5}`),
	}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	writeFile(t, dir, defaultPricingOverrideName,
		"version: 1\ncurrency: USD\nmodels:\n  - provider: openai-compatible\n    id: llama3.2\n    output_per_mtok: 9.0\n")
	cfg := config{DBPath: filepath.Join(dir, "gw.db")}
	catV2 := strings.Replace(testCatalogueV1, "input_per_mtok: 1.0", "input_per_mtok: 1.5", 1)

	key := gk.Plaintext.Reveal()
	cost := func(addr, model string) string {
		t.Helper()
		code, hdr, body := postChatHeader(t, addr, key, `{"model":"ollama/`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		if code != 200 {
			t.Fatalf("%s = %d %s", model, code, body)
		}
		return hdr.Get("x-gw-cost")
	}
	phases := []struct {
		name          string
		catalogue     string
		llama, pinned string
	}{
		{"release 1", testCatalogueV1, "0.000012000", "0.000017000"},
		{"release 2", catV2, "0.000013500", "0.000017000"},
	}
	for _, p := range phases {
		log, _ := capturedLogger()
		cat, err := loadPricingFrom([]byte(p.catalogue), cfg, log)
		if err != nil {
			t.Fatalf("%s: %v", p.name, err)
		}
		mgr := snapshot.NewManager(st, nil, snapshot.Options{})
		if err := mgr.Start(ctx); err != nil {
			t.Fatal(err)
		}
		g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), discardLogger(), dataplane.Deps{
			Snapshots: mgr.Holder(),
			Providers: provider.Default(),
			Pricing:   cat,
		}, admin.Deps{})
		if err := g.start(); err != nil {
			t.Fatalf("%s: start: %v", p.name, err)
		}
		if got := cost(g.dataAddr(), "llama3.2"); got != p.llama {
			t.Errorf("%s: llama3.2 x-gw-cost = %q, want %q", p.name, got, p.llama)
		}
		if got := cost(g.dataAddr(), "pinned"); got != p.pinned {
			t.Errorf("%s: pinned x-gw-cost = %q, want %q", p.name, got, p.pinned)
		}
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := g.shutdown(sctx); err != nil {
			t.Errorf("%s: shutdown: %v", p.name, err)
		}
		cancel()
		mgr.Stop()
	}
}
