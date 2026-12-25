package dataplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	vecFloat  = `[0.1,0.2,0.3]`
	usage5    = `{"prompt_tokens":5,"total_tokens":5}`
	sentinelV = "SENTINEL-VECTOR-5d2e"
)

// embedReply answers an embeddings request with n vectors, each vec, and usage
// when it is not empty. The recorder in front of the handler has already
// drained the body, so the caller says how many vectors the input needs.
func embedReply(n int, vec, usage string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		var sb strings.Builder
		sb.WriteString(`{"object":"list","data":[`)
		for i := range n {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, `{"object":"embedding","index":%d,"embedding":%s}`, i, vec)
		}
		sb.WriteString(`],"model":"up-gpt"`)
		if usage != "" {
			sb.WriteString(`,"usage":` + usage)
		}
		sb.WriteString(`}`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, sb.String())
	}
}

// embBody builds an embeddings request body. input is raw JSON.
func embBody(model, input, extra string) string {
	b := `{"model":"` + model + `","input":` + input
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

func quoted(s string) string { return `"` + s + `"` }

func TestEmbeddingsHappyPath(t *testing.T) {
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	srv := e.server()

	resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", quoted(sentinelPrompt), ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !traceRE.MatchString(resp.Header.Get("x-gw-trace-id")) {
		t.Errorf("x-gw-trace-id = %q", resp.Header.Get("x-gw-trace-id"))
	}
	if got := resp.Header.Get("x-gw-provider"); got != "mock" {
		t.Errorf("x-gw-provider = %q, want mock", got)
	}
	var out struct {
		Object string `json:"object"`
		Model  string `json:"model"`
		Data   []struct {
			Object    string    `json:"object"`
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage map[string]int `json:"usage"`
	}
	must(t, json.Unmarshal([]byte(body), &out))
	if out.Object != "list" || out.Model != "mock/gpt-test" {
		t.Errorf("object = %q model = %q, want list and the caller's slug", out.Object, out.Model)
	}
	if len(out.Data) != 1 || out.Data[0].Object != "embedding" || out.Data[0].Index != 0 || len(out.Data[0].Embedding) != 3 {
		t.Errorf("data = %+v", out.Data)
	}
	if out.Usage["prompt_tokens"] != 5 || out.Usage["total_tokens"] != 5 {
		t.Errorf("usage = %v", out.Usage)
	}

	var upReq struct{ Model string }
	must(t, json.Unmarshal([]byte(up.lastBody()), &upReq))
	if upReq.Model != "up-gpt" {
		t.Errorf("upstream model = %q, want up-gpt", upReq.Model)
	}
	if got := up.lastAuth(); got != "Bearer "+providerSecret {
		t.Errorf("upstream Authorization = %q", got)
	}
	ev := e.events.next(t)
	if ev.Surface != canonical.SurfaceEmbeddings || ev.Outcome != telemetry.OutcomeOK || ev.UsageSource != telemetry.UsageProvider ||
		ev.Usage.PromptTokens != 5 || ev.Usage.TotalTokens != 5 || ev.Usage.CompletionTokens != 0 {
		t.Errorf("event = %+v", ev)
	}
	if ev.TraceID != resp.Header.Get("x-gw-trace-id") || ev.Status != 200 || ev.ProviderSlug != "mock" || ev.Model != "gpt-test" {
		t.Errorf("event identity = %+v", ev)
	}
}

func TestEmbeddingsInputForms(t *testing.T) {
	tests := []struct {
		name  string
		input string
		items int
	}{
		{"string", `"hello world"`, 1},
		{"string array", `["a","b","c"]`, 3},
		{"token array", `[1, 2,3]`, 1},
		{"token batches", `[[1,2],[3]]`, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, up := newChatEnv(t, embedReply(tt.items, vecFloat, usage5), envOpts{})
			resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", tt.input, ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != 200 {
				t.Fatalf("status = %d, body %s", resp.StatusCode, body)
			}
			var out struct{ Data []json.RawMessage }
			must(t, json.Unmarshal([]byte(body), &out))
			if len(out.Data) != tt.items {
				t.Errorf("vectors = %d, want %d", len(out.Data), tt.items)
			}
			// json.Marshal compacts the output of a Marshaler, so insignificant
			// whitespace in the caller's input is dropped; every value and its
			// number formatting must still arrive unchanged.
			var compact bytes.Buffer
			must(t, json.Compact(&compact, []byte(tt.input)))
			if !strings.Contains(up.lastBody(), `"input":`+compact.String()) {
				t.Errorf("upstream body %s does not carry the input verbatim (%s)", up.lastBody(), compact.String())
			}
		})
	}
}

func TestEmbeddingsPassesDimensionsEncodingAndExtra(t *testing.T) {
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings",
		embBody("mock/gpt-test", `"hi"`, `"dimensions":256,"encoding_format":"float","user":"u-1","input_type":"query","truncate":"END"`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	var sent map[string]any
	must(t, json.Unmarshal([]byte(up.lastBody()), &sent))
	want := map[string]any{"model": "up-gpt", "input": "hi", "dimensions": 256.0, "encoding_format": "float", "user": "u-1", "input_type": "query", "truncate": "END"}
	if len(sent) != len(want) {
		t.Errorf("upstream got %v, want exactly %v", sent, want)
	}
	for k, v := range want {
		if sent[k] != v {
			t.Errorf("upstream %s = %v, want %v", k, sent[k], v)
		}
	}
}

func TestEmbeddingsBase64PassThrough(t *testing.T) {
	e, up := newChatEnv(t, embedReply(2, `"AAECAw=="`, usage5), envOpts{})
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `["a","b"]`, `"encoding_format":"base64"`))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	if n := strings.Count(body, `"embedding":"AAECAw=="`); n != 2 {
		t.Errorf("base64 vectors in reply = %d, want 2: %s", n, body)
	}
	if !strings.Contains(up.lastBody(), `"encoding_format":"base64"`) {
		t.Errorf("upstream body = %s", up.lastBody())
	}
}

func TestEmbeddingsRejectsInvalidRequests(t *testing.T) {
	items := make([]string, canonical.MaxEmbeddingItems+1)
	for i := range items {
		items[i] = `"` + sentinelPrompt + `"`
	}
	tooMany := "[" + strings.Join(items, ",") + "]"
	big := embBody("mock/gpt-test", quoted(strings.Repeat(sentinelPrompt, 40)), "")
	tests := []struct {
		name       string
		body       string
		opts       Options
		wantStatus int
		wantCode   string
	}{
		{name: "invalid JSON", body: `{"model":`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "empty body", body: ``, wantStatus: 400, wantCode: "invalid_request"},
		{name: "missing model", body: `{"input":"` + sentinelPrompt + `"}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "missing input", body: `{"model":"mock/gpt-test"}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "null input", body: `{"model":"mock/gpt-test","input":null}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "empty string", body: embBody("mock/gpt-test", `""`, ""), wantStatus: 400, wantCode: "invalid_request"},
		{name: "empty array", body: embBody("mock/gpt-test", `[]`, ""), wantStatus: 400, wantCode: "invalid_request"},
		{name: "mixed array", body: embBody("mock/gpt-test", `["`+sentinelPrompt+`",1]`, ""), wantStatus: 400, wantCode: "invalid_request"},
		{name: "object input", body: embBody("mock/gpt-test", `{"text":"`+sentinelPrompt+`"}`, ""), wantStatus: 400, wantCode: "invalid_request"},
		{name: "too many items", body: embBody("mock/gpt-test", tooMany, ""), wantStatus: 400, wantCode: "invalid_request"},
		{name: "bad encoding_format", body: embBody("mock/gpt-test", quoted(sentinelPrompt), `"encoding_format":"hex"`), wantStatus: 400, wantCode: "invalid_request"},
		{name: "dimensions zero", body: embBody("mock/gpt-test", quoted(sentinelPrompt), `"dimensions":0`), wantStatus: 400, wantCode: "invalid_request"},
		{name: "dimensions wrong type", body: embBody("mock/gpt-test", quoted(sentinelPrompt), `"dimensions":"big"`), wantStatus: 400, wantCode: "invalid_request"},
		{name: "model wrong type", body: `{"model":7,"input":"` + sentinelPrompt + `"}`, wantStatus: 400, wantCode: "invalid_request"},
		{name: "body over the limit", body: big, opts: Options{MaxBodyBytes: 512}, wantStatus: 413, wantCode: "request_too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{opts: tt.opts})
			resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", tt.body)
			body := readAll(t, resp.Body)
			if resp.StatusCode != tt.wantStatus || errCode(t, body) != tt.wantCode {
				t.Errorf("status = %d body = %s, want %d %s", resp.StatusCode, body, tt.wantStatus, tt.wantCode)
			}
			if strings.Contains(body, sentinelPrompt) {
				t.Errorf("error message echoes the input: %s", body)
			}
			if up.calls.Load() != 0 {
				t.Error("upstream was contacted for a bad request")
			}
			if ev := e.events.next(t); ev.Surface != canonical.SurfaceEmbeddings || ev.Outcome != telemetry.OutcomeError {
				t.Errorf("event = %+v", ev)
			}
		})
	}
}

func TestEmbeddingsCostWithZeroOutputPrice(t *testing.T) {
	e, _ := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{pricing: testCatalog(t)})
	e.addModel("mock", "emb", "up-emb", `{"input_per_mtok":0.1,"output_per_mtok":0}`)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/emb", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	ev := e.events.next(t)
	// 0.1 USD per Mtok is 100 nano-USD per token; 5 tokens cost 500.
	if !ev.Priced || ev.CostNanoUSD != 500 {
		t.Fatalf("event priced=%v cost=%d, want priced 500", ev.Priced, ev.CostNanoUSD)
	}
	if got := resp.Header.Get("x-gw-cost"); got != "0.000000500" {
		t.Errorf("x-gw-cost = %q, want 0.000000500", got)
	}
}

func TestEmbeddingsUnpricedModelWarnsOnceAndCostsZero(t *testing.T) {
	e, _ := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{}) // no catalogue
	srv := e.server()
	for range 2 {
		resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
		_ = readAll(t, resp.Body)
		if got := resp.Header.Get("x-gw-cost"); got != "" {
			t.Errorf("x-gw-cost = %q for an unpriced model, want it omitted", got)
		}
		if ev := e.events.next(t); ev.CostNanoUSD != 0 || ev.Priced {
			t.Errorf("event = %+v, want cost 0 and Priced false", ev)
		}
	}
	if n := strings.Count(e.logs.String(), "model has no price"); n != 1 {
		t.Errorf("%d warn lines for the same model, want exactly 1", n)
	}
}

func TestEmbeddingsUsageEstimatedWhenProviderOmitsIt(t *testing.T) {
	tests := []struct {
		name  string
		input string
		items int
		want  int
	}{
		{"text bytes", `"hello world"`, 1, estimateTokens(len("hello world"))},
		{"text array", `["abcdefg","hij"]`, 2, estimateTokens(10)},
		{"token ids", `[1,2,3,4]`, 1, 4},
		{"token batches", `[[1,2],[3]]`, 2, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, embedReply(tt.items, vecFloat, ""), envOpts{})
			resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", tt.input, ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != 200 {
				t.Fatalf("status = %d, body %s", resp.StatusCode, body)
			}
			ev := e.events.next(t)
			if ev.UsageSource != telemetry.UsageEstimated || ev.Usage.PromptTokens != tt.want || ev.Usage.TotalTokens != tt.want {
				t.Errorf("event usage = %+v source %v, want estimated %d", ev.Usage, ev.UsageSource, tt.want)
			}
			var out struct{ Usage map[string]int }
			must(t, json.Unmarshal([]byte(body), &out))
			if out.Usage["prompt_tokens"] != tt.want {
				t.Errorf("reply usage = %v, want %d", out.Usage, tt.want)
			}
		})
	}
}

func TestEmbeddingsAdmissionDoesNotReserveOutput(t *testing.T) {
	e, _ := pricedAdmissionEnv(t, embedReply(1, vecFloat, usage5))
	e.setPolicy(store.ScopeOrg, e.orgID, `{"budget_enforcement":"strict"}`)
	// The limit covers the input cost but not the chat default output
	// reservation (4,096 tokens at 2,000 nano-USD).
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000, 0)

	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hello"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status = %d, body %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("x-gw-warning"); got != "" {
		t.Errorf("x-gw-warning = %q, want none: embeddings have no output to clamp", got)
	}
	// 5 provider-reported tokens at 1,000 nano-USD each, nothing left reserved.
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Spent != 5000 || got.Reserved != 0 {
		t.Errorf("budget = %+v, want spent 5000 and nothing reserved", got)
	}
}

func TestEmbeddingsBudgetExhausted429(t *testing.T) {
	e, up := pricedAdmissionEnv(t, embedReply(1, vecFloat, usage5))
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1000, 0)
	srv := e.server()

	resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hello"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("first request: %d %s", resp.StatusCode, body)
	}
	resp = e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hello"`, ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 429 {
		t.Fatalf("second request: %d %s, want 429", resp.StatusCode, body)
	}
	if ee := decodeErr(t, body); ee.Error.Code != "insufficient_quota" || ee.Error.Type != "insufficient_quota" {
		t.Errorf("error = %+v", ee.Error)
	}
	if got := resp.Header.Get("x-gw-budget-exhausted"); got != "key" {
		t.Errorf("x-gw-budget-exhausted = %q, want key", got)
	}
	if up.calls.Load() != 1 {
		t.Errorf("upstream called %d times, want 1", up.calls.Load())
	}
}

func TestEmbeddingsRPMLimit429(t *testing.T) {
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{now: frozenClock()})
	e.keyPolicy(`{"rate_limits":{"rpm":1}}`)
	srv := e.server()

	resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("first request: %d %s", resp.StatusCode, body)
	}
	resp = e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 429 {
		t.Fatalf("second request: %d %s, want 429", resp.StatusCode, body)
	}
	if ee := decodeErr(t, body); ee.Error.Code != "rate_limit_exceeded" || ee.Error.Type != "requests" {
		t.Errorf("error = %+v", ee.Error)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" || ra == "0" {
		t.Errorf("Retry-After = %q", ra)
	}
	if up.calls.Load() != 1 {
		t.Errorf("upstream called %d times, want 1", up.calls.Load())
	}
}

func TestEmbeddingsFallbackAndRetry(t *testing.T) {
	e := routeEnv(t, envOpts{pricing: testCatalog(t)}, fb2+`,"retry":{"attempts":1,"backoff":"none"}}`)
	up1 := e.addUpstream("up1", failWith(503), `{"input_per_mtok":1,"output_per_mtok":0}`)
	up2 := e.addUpstream("up2", embedReply(1, vecFloat, usage5), `{"input_per_mtok":100,"output_per_mtok":0}`)

	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("team-default", `"hi"`, ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("x-gw-provider"); got != "up2" {
		t.Errorf("x-gw-provider = %q, want up2", got)
	}
	if up1.calls.Load() != 2 || up2.calls.Load() != 1 {
		t.Errorf("calls up1=%d up2=%d, want 2 and 1", up1.calls.Load(), up2.calls.Load())
	}
	ev := e.events.next(t)
	if ev.Attempts != 3 || ev.Fallbacks != 1 || ev.ProviderSlug != "up2" {
		t.Errorf("event attempts=%d fallbacks=%d provider=%q", ev.Attempts, ev.Fallbacks, ev.ProviderSlug)
	}
	// 5 tokens at the served target's 100 USD per Mtok (100,000 nano-USD per token).
	if want := int64(5 * 100_000); !ev.Priced || ev.CostNanoUSD != want {
		t.Errorf("cost = %d (priced %v), want %d from the served target", ev.CostNanoUSD, ev.Priced, want)
	}
	if !strings.Contains(up2.lastBody(), `"model":"up-up2"`) {
		t.Errorf("second upstream saw %s, want its own upstream id", up2.lastBody())
	}
}

func TestEmbeddingsAliasRoutesToConfig(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"model":"up1/m"}`)
	up := e.addUpstream("up1", embedReply(1, vecFloat, usage5))
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("team-default", `"hi"`, ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || up.calls.Load() != 1 {
		t.Fatalf("status %d calls %d %s", resp.StatusCode, up.calls.Load(), body)
	}
	if !strings.Contains(up.lastBody(), `"model":"up-gpt"`) {
		t.Errorf("upstream body should carry the upstream id: %s", up.lastBody())
	}
	var out struct{ Model string }
	must(t, json.Unmarshal([]byte(body), &out))
	if out.Model != "team-default" {
		t.Errorf("model = %q, want the alias the caller used", out.Model)
	}
}

func TestEmbeddingsKeyConfigRoutes(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	up := e.addUpstream("up1", embedReply(1, vecFloat, usage5))
	e.setKeyConfig(e.setConfig("key", `{"model":"up1/m"}`))
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("whatever-the-caller-typed", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 || up.calls.Load() != 1 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
}

func TestEmbeddingsPolicyAllowDeny(t *testing.T) {
	tests := []struct {
		name, policy, model, wantCode string
	}{
		{"not allowed", `{"allow":["local/*"]}`, "mock/gpt-test", "model_not_allowed"},
		{"denied", `{"deny":["mock/gpt-test"]}`, "mock/gpt-test", "model_denied"},
		{"deny beats allow", `{"allow":["*"],"deny":["mock/*"]}`, "mock/gpt-test", "model_denied"},
		{"unknown name is not allowed", `{"allow":["local/*"]}`, "nonexistent/model", "model_not_allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
			e.keyPolicy(tt.policy)
			resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody(tt.model, `"hi"`, ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != http.StatusForbidden || errCode(t, body) != tt.wantCode {
				t.Fatalf("status = %d body = %s, want 403 %s", resp.StatusCode, body, tt.wantCode)
			}
			if up.calls.Load() != 0 {
				t.Error("upstream was contacted for a refused model")
			}
		})
	}
}

func TestEmbeddingsDenyBehindAliasSkipsTarget(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`}`)
	up1 := e.addUpstream("up1", embedReply(1, vecFloat, usage5))
	up2 := e.addUpstream("up2", embedReply(1, vecFloat, usage5))
	e.keyPolicy(`{"allow":["team-default"],"deny":["up1/*"]}`)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("team-default", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up1.calls.Load() != 0 || up2.calls.Load() != 1 {
		t.Errorf("up1=%d up2=%d, want 0 and 1", up1.calls.Load(), up2.calls.Load())
	}
}

func TestEmbeddingsDenyAllTargets403(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`}`)
	up1 := e.addUpstream("up1", embedReply(1, vecFloat, usage5))
	up2 := e.addUpstream("up2", embedReply(1, vecFloat, usage5))
	e.keyPolicy(`{"allow":["team-default"],"deny":["up1/*","up2/*"]}`)
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("team-default", `"hi"`, ""))
	body := readAll(t, resp.Body)
	if ee := decodeErr(t, body); resp.StatusCode != 403 || ee.Error.Code != "model_denied" {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up1.calls.Load()+up2.calls.Load() != 0 {
		t.Error("a denied request reached an upstream")
	}
}

func TestEmbeddingsRequiredMetadataMissingIs400(t *testing.T) {
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"required_metadata":["feature"]}`)
	srv := e.server()

	resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 400 || errCode(t, body) != "missing_metadata" || !strings.Contains(body, "feature") {
		t.Fatalf("status = %d body = %s, want 400 missing_metadata", resp.StatusCode, body)
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted")
	}
	resp = e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""), "x-gw-metadata", `{"feature":"x"}`)
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("with metadata: %d %s", resp.StatusCode, body)
	}
}

func TestEmbeddingsUnsupportedProviderIs400(t *testing.T) {
	// The wrapped adapter type does not implement provider.Embedder.
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{registry: newRegistry(t, providerHooks{})})
	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 400 || errCode(t, body) != "unsupported_capability" {
		t.Fatalf("status = %d body = %s, want 400 unsupported_capability", resp.StatusCode, body)
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted for an unsupported provider")
	}
}

// chatOnlyType is the real adapter registered under another type id with only
// the chat capabilities, so a leaf on it must be skipped for embeddings.
type chatOnlyType struct{ provider.Provider }

func (c chatOnlyType) Manifest() provider.Manifest {
	m := c.Provider.Manifest()
	m.ID = "chat-only"
	m.Capabilities = []provider.Capability{provider.CapChat, provider.CapStream}
	return m
}

func TestEmbeddingsAliasSkipsChatOnlyLeaf(t *testing.T) {
	reg := provider.NewRegistry()
	must(t, reg.Register(func() provider.Provider {
		p, err := provider.Default().New("openai-compatible")
		must(t, err)
		return p
	}))
	must(t, reg.Register(func() provider.Provider {
		p, err := provider.Default().New("openai-compatible")
		must(t, err)
		return chatOnlyType{p}
	}))
	e, _ := newChatEnv(t, okChat, envOpts{registry: reg})
	e.setAlias("team-default", e.setConfig("cfg", fb2+`}`))

	chatUp := &upstreamRecorder{handler: okChat}
	srv := httptest.NewServer(chatUp)
	t.Cleanup(srv.Close)
	p, err := e.st.CreateProvider(t.Context(), store.Provider{OrgID: e.orgID, Slug: "up1", Type: "chat-only", Name: "up1", BaseURL: srv.URL + "/v1", Enabled: true})
	must(t, err)
	_, err = e.st.CreateModel(t.Context(), store.Model{ProviderID: p.ID, Name: "m", UpstreamID: "up-gpt", Enabled: true})
	must(t, err)
	emb := e.addUpstream("up2", embedReply(1, vecFloat, usage5)) // also rebuilds the snapshot

	resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("team-default", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("x-gw-provider"); got != "up2" {
		t.Errorf("x-gw-provider = %q, want up2", got)
	}
	if chatUp.calls.Load() != 0 || emb.calls.Load() != 1 {
		t.Errorf("chat-only calls=%d embedding calls=%d, want 0 and 1", chatUp.calls.Load(), emb.calls.Load())
	}
}

func TestEmbeddingsUnknownSlugIs404(t *testing.T) {
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	srv := e.server()
	for _, m := range []string{"mock/nope", "nosuchname"} {
		resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody(m, `"hi"`, ""))
		body := readAll(t, resp.Body)
		if resp.StatusCode != 404 || errCode(t, body) != "model_not_found" {
			t.Errorf("%s: %d %s, want 404 model_not_found", m, resp.StatusCode, body)
		}
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted")
	}
}

func TestEmbeddingsAuthRunsFirst(t *testing.T) {
	e, up := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"allow":[],"required_metadata":["feature"]}`)
	srv := e.server()
	tests := []struct{ name, token string }{
		{"no key", ""},
		{"unknown key", "gw-not-a-real-key"},
		{"disabled key", e.disabledToken},
		{"expired key", e.expiredToken},
	}
	var first string
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := e.doPathCtx(t.Context(), srv, tc.token, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != 401 || errCode(t, body) != "invalid_api_key" {
				t.Fatalf("status = %d body = %s, want 401 invalid_api_key", resp.StatusCode, body)
			}
			if first == "" {
				first = body
			} else if body != first {
				t.Errorf("401 body differs between failure modes:\n%s\n%s", first, body)
			}
		})
	}
	if up.calls.Load() != 0 {
		t.Error("upstream was contacted for an unauthenticated request")
	}
}

func TestEmbeddingsVectorCountMismatchIs502(t *testing.T) {
	tests := []struct {
		name  string
		reply http.HandlerFunc
	}{
		{"too few", embedReply(1, vecFloat, usage5)},
		{"too many", embedReply(3, vecFloat, usage5)},
		{"index out of range", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1]},{"object":"embedding","index":9,"embedding":[1]}],"model":"x"}`)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, up := newChatEnv(t, tt.reply, envOpts{})
			resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `["a","b"]`, ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != 502 || errCode(t, body) != "upstream_error" {
				t.Fatalf("status = %d body = %s, want 502 upstream_error", resp.StatusCode, body)
			}
			if up.calls.Load() != 1 {
				t.Errorf("upstream calls = %d: a successful but wrong reply must not be retried", up.calls.Load())
			}
			if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeError {
				t.Errorf("event = %+v", ev)
			}
		})
	}
}

func TestEmbeddingsUpstreamErrorsMapped(t *testing.T) {
	tests := []struct {
		name       string
		upstream   http.HandlerFunc
		opts       Options
		wantStatus int
		wantCode   string
	}{
		{name: "429", upstream: status(429, "7"), wantStatus: 429, wantCode: "upstream_rate_limited"},
		{name: "500", upstream: status(500, ""), wantStatus: 502, wantCode: "upstream_unavailable"},
		{name: "401 is never passed on", upstream: status(401, ""), wantStatus: 502, wantCode: "upstream_auth_error"},
		{
			name: "timeout", opts: Options{RequestTimeout: 50 * time.Millisecond},
			upstream: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, wantStatus: 504, wantCode: "upstream_timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, tt.upstream, envOpts{opts: tt.opts})
			resp := e.doPath(e.server(), http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != tt.wantStatus || errCode(t, body) != tt.wantCode {
				t.Fatalf("status = %d body = %s, want %d %s", resp.StatusCode, body, tt.wantStatus, tt.wantCode)
			}
			if tt.wantStatus == 429 && resp.Header.Get("Retry-After") != "7" {
				t.Errorf("Retry-After = %q, want 7", resp.Header.Get("Retry-After"))
			}
			if strings.Contains(body, providerSecret) {
				t.Error("provider secret in error body")
			}
		})
	}
}

func TestEmbeddingsClientDisconnectIsClientClosed(t *testing.T) {
	arrived := make(chan struct{}, 1)
	e, _ := pricedAdmissionEnv(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	})
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/embeddings", strings.NewReader(embBody("mock/gpt-test", `"hi"`, "")))
		req.Header.Set("Authorization", "Bearer "+e.token)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	ev := e.events.next(t)
	if ev.Outcome != telemetry.OutcomeClientClosed || ev.Surface != canonical.SurfaceEmbeddings {
		t.Fatalf("event = %+v, want client_closed on embeddings", ev)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Reserved != 0 || got.Spent != 0 {
		t.Errorf("budget = %+v, want everything released", got)
	}
}

func TestEmbeddingsMethodNotAllowed(t *testing.T) {
	e, _ := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	resp := e.doPath(e.server(), http.MethodGet, "/v1/embeddings", "")
	_ = readAll(t, resp.Body)
	if resp.StatusCode != 405 || resp.Header.Get("Allow") != "POST" {
		t.Errorf("status = %d Allow = %q, want 405 POST", resp.StatusCode, resp.Header.Get("Allow"))
	}
}

func TestEmbeddingsHotPathNoStoreAccess(t *testing.T) {
	e, _ := newChatEnv(t, embedReply(1, vecFloat, usage5), envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*"]}`)
	mgr := snapshot.NewManager(e.st, e.dec, snapshot.Options{})
	must(t, mgr.Start(t.Context()))
	t.Cleanup(mgr.Stop)
	e.handler = NewHandler(Deps{Snapshots: mgr.Holder(), Providers: e.reg, Usage: e.events})
	srv := e.server()

	must(t, e.st.Close())

	resp := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("embeddings after store close: %d %s", resp.StatusCode, body)
	}
	resp = e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("local/llama", `"hi"`, ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 403 {
		t.Fatalf("disallowed embeddings after store close: %d %s", resp.StatusCode, body)
	}
}

func TestEmbeddingsLogsHaveNoBodiesOrSecrets(t *testing.T) {
	var n atomic.Int32
	e, _ := newChatEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			embedReply(1, `[`+`0.5`+`]`, usage5)(w, r)
			return
		}
		http.Error(w, `{"error":{"message":"`+sentinelPrompt+` `+providerSecret+`"}}`, http.StatusInternalServerError)
	}, envOpts{})
	srv := e.server()

	ok := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", quoted(sentinelPrompt), ""))
	_ = readAll(t, ok.Body)
	bad := e.doPath(srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", quoted(sentinelPrompt), ""))
	_ = readAll(t, bad.Body)
	unauth := e.doPathCtx(t.Context(), srv, "gw-not-a-key", http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", quoted(sentinelPrompt), ""))
	_ = readAll(t, unauth.Body)

	logs := e.logs.String()
	for _, s := range []string{sentinelPrompt, sentinelV, providerSecret, e.token, "gw-not-a-key"} {
		if strings.Contains(logs, s) {
			t.Errorf("logs contain %q:\n%s", s, logs)
		}
	}
	b, err := json.Marshal(e.events.next(t))
	must(t, err)
	if strings.Contains(string(b), sentinelPrompt) || strings.Contains(string(b), e.token) {
		t.Errorf("event JSON leaks input or key: %s", b)
	}
	if !strings.Contains(logs, ok.Header.Get("x-gw-trace-id")) {
		t.Error("no log line carries the trace id")
	}
}
