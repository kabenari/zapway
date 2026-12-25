package dataplane

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// Synthetic prices: 1.0 USD per Mtok in, 2.0 out. 3 in + 1 out is 5000 nano-USD.
const costCatalogYAML = `
version: 1
currency: USD
updated: 2026-01-01
models:
  - provider: openai-compatible
    id: up-gpt
    input_per_mtok: 1.0
    output_per_mtok: 2.0
`

const (
	threeInOneOut  = `{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}`
	costFor3In1Out = 5000
)

func testCatalog(t *testing.T) *pricing.Catalog {
	t.Helper()
	c, err := pricing.ParseCatalog([]byte(costCatalogYAML))
	must(t, err)
	return c
}

// usage3in1out answers non-stream with 3/1 tokens and streams with a 3/1 usage chunk.
func usage3in1out(w http.ResponseWriter, r *http.Request) {
	// The recorder in front of the handler has already drained the body, so
	// the adapter's Accept header says which mode this is.
	if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		sseFrames(w, roleChunk, chunkJSON("ok"), finishChunk,
			`{"id":"chatcmpl-up","object":"chat.completion.chunk","created":1,"model":"up-gpt","choices":[],"usage":`+threeInOneOut+`}`,
			"[DONE]")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"chatcmpl-up","object":"chat.completion","created":1,"model":"up-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":`+threeInOneOut+`}`)
}

func newPricedEnv(t *testing.T, h http.HandlerFunc) *env {
	t.Helper()
	e, _ := newChatEnv(t, h, envOpts{pricing: testCatalog(t)})
	return e
}

func TestCostFromCatalogue(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "non-stream"
		extra := ""
		if stream {
			name, extra = "stream", `"stream":true`
		}
		t.Run(name, func(t *testing.T) {
			e := newPricedEnv(t, usage3in1out)
			resp := e.do(e.server(), chatBody("mock/gpt-test", extra))
			readAll(t, resp.Body)
			ev := e.events.next(t)
			if !ev.Priced || ev.CostNanoUSD != costFor3In1Out || ev.UsageSource != telemetry.UsageProvider {
				t.Errorf("event = %+v, want priced cost %d", ev, costFor3In1Out)
			}
		})
	}
}

func TestCostModelOverrideWins(t *testing.T) {
	e := newPricedEnv(t, usage3in1out)
	_, err := e.st.CreateModel(t.Context(), store.Model{
		ProviderID: e.mockProvID, Name: "pinned", UpstreamID: "up-gpt", Enabled: true,
		PricingOverride: json.RawMessage(`{"input_per_mtok":10,"output_per_mtok":20}`),
	})
	must(t, err)
	e.rebuild()
	srv := e.server()

	resp := e.do(srv, chatBody("mock/pinned", ""))
	readAll(t, resp.Body)
	if ev := e.events.next(t); !ev.Priced || ev.CostNanoUSD != 50_000 {
		t.Errorf("override event = %+v, want cost 50000", ev)
	}
	// A per-field override: output only keeps the catalogue's input price.
	_, err = e.st.CreateModel(t.Context(), store.Model{
		ProviderID: e.mockProvID, Name: "out-only", UpstreamID: "up-gpt", Enabled: true,
		PricingOverride: json.RawMessage(`{"output_per_mtok":20}`),
	})
	must(t, err)
	e.rebuild()
	resp = e.do(srv, chatBody("mock/out-only", ""))
	readAll(t, resp.Body)
	// 3 tokens at the catalogue's 1.0 plus 1 token at the override's 20.0 per
	// Mtok is 3000 + 20000 nano-USD.
	if ev := e.events.next(t); ev.CostNanoUSD != 23_000 {
		t.Errorf("partial override cost = %d, want 23000", ev.CostNanoUSD)
	}
}

func TestCostPartialStreamIsPriced(t *testing.T) {
	rates := pricing.NewRates(1_000_000_000, 2_000_000_000)

	t.Run("client closed", func(t *testing.T) {
		e := newPricedEnv(t, func(w http.ResponseWriter, r *http.Request) {
			sseFrames(w, roleChunk, chunkJSON("Hello partial output"))
			<-r.Context().Done()
		})
		ctx, cancel := context.WithCancel(t.Context())
		resp := e.doCtx(ctx, e.server(), e.token, chatBody("mock/gpt-test", `"stream":true`))
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			must(t, err)
			if strings.Contains(line, "Hello partial output") {
				break
			}
		}
		cancel()
		_ = resp.Body.Close()
		ev := e.events.next(t)
		if ev.Outcome != telemetry.OutcomeClientClosed || ev.UsageSource != telemetry.UsageEstimated {
			t.Fatalf("event = %+v", ev)
		}
		if !ev.Priced || ev.CostNanoUSD == 0 || ev.CostNanoUSD != rates.Cost(ev.Usage) {
			t.Errorf("event = %+v, want priced from the settled usage", ev)
		}
	})

	t.Run("stream error", func(t *testing.T) {
		e := newPricedEnv(t, func(w http.ResponseWriter, _ *http.Request) {
			sseFrames(w, roleChunk, chunkJSON("a"), chunkJSON("b"))
			panic(http.ErrAbortHandler)
		})
		resp := e.do(e.server(), chatBody("mock/gpt-test", `"stream":true`))
		readAll2(t, resp)
		ev := e.events.next(t)
		if ev.Outcome != telemetry.OutcomeStreamError || ev.UsageSource != telemetry.UsageEstimated {
			t.Fatalf("event = %+v", ev)
		}
		if !ev.Priced || ev.CostNanoUSD == 0 || ev.CostNanoUSD != rates.Cost(ev.Usage) {
			t.Errorf("event = %+v, want priced from the settled usage", ev)
		}
	})
}

func TestUnpricedModel(t *testing.T) {
	e, _ := newChatEnv(t, usage3in1out, envOpts{}) // no catalogue
	srv := e.server()
	for range 2 {
		resp := e.do(srv, chatBody("mock/gpt-test", ""))
		readAll(t, resp.Body)
		if got := resp.Header.Get("x-gw-cost"); got != "" {
			t.Errorf("x-gw-cost = %q for an unpriced model, want it omitted", got)
		}
		if ev := e.events.next(t); ev.CostNanoUSD != 0 || ev.Priced {
			t.Errorf("event = %+v, want cost 0 and Priced false", ev)
		}
	}
	logs := e.logs.String()
	if n := strings.Count(logs, "model has no price"); n != 1 {
		t.Errorf("%d warn lines for the same model, want exactly 1\n%s", n, logs)
	}
	for _, want := range []string{`"provider_type":"openai-compatible"`, `"model":"up-gpt"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s:\n%s", want, logs)
		}
	}
	for _, bad := range []string{providerSecret, e.token, sentinelPrompt, sentinelReply} {
		if strings.Contains(logs, bad) {
			t.Errorf("log leaks %q", bad)
		}
	}
}

func TestUnauthorizedAndRejectedHaveNoCost(t *testing.T) {
	e := newPricedEnv(t, usage3in1out)
	srv := e.server()
	for name, resp := range map[string]*reply{
		"401": e.doCtx(t.Context(), srv, "gw-not-a-key", chatBody("mock/gpt-test", "")),
		"404": e.do(srv, chatBody("mock/nope", "")),
	} {
		readAll(t, resp.Body)
		if got := resp.Header.Get("x-gw-cost"); got != "" {
			t.Errorf("%s: x-gw-cost = %q", name, got)
		}
		ev := e.events.next(t)
		if ev.CostNanoUSD != 0 || ev.Priced || ev.UsageSource != telemetry.UsageNone {
			t.Errorf("%s: event = %+v, want no cost and UsageNone", name, ev)
		}
	}
}

func TestCostHeaderNonStreamOnly(t *testing.T) {
	e := newPricedEnv(t, usage3in1out)
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	readAll(t, resp.Body)
	ev := e.events.next(t)
	if got, want := resp.Header.Get("x-gw-cost"), pricing.FormatUSD(ev.CostNanoUSD); got != want || got != "0.000005000" {
		t.Errorf("x-gw-cost = %q, want %q (0.000005000)", got, want)
	}

	resp = e.do(srv, chatBody("mock/gpt-test", `"stream":true`))
	readAll(t, resp.Body)
	e.events.next(t)
	if _, ok := resp.Header["X-Gw-Cost"]; ok {
		t.Errorf("stream response carries x-gw-cost: %v", resp.Header)
	}
}
