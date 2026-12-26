package dataplane

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

func failWith(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream said no","type":"x"}}`)
	}
}

func streamOK(w http.ResponseWriter, _ *http.Request) {
	sseFrames(w, roleChunk, chunkJSON("hi"), finishChunk, "[DONE]")
}

const fb2 = `{"strategy":{"mode":"fallback"},"targets":[{"model":"up1/m"},{"model":"up2/m"}]`

// routeEnv is an env with an alias "team-default" for config body.
func routeEnv(t *testing.T, eo envOpts, body string) *env {
	t.Helper()
	e, _ := newChatEnv(t, okChat, eo)
	e.setAlias("team-default", e.setConfig("cfg", body))
	return e
}

func TestRouteFallbackServesSecondTarget(t *testing.T) {
	cat := testCatalog(t)
	e := routeEnv(t, envOpts{pricing: cat}, fb2+`}`)
	up1 := e.addUpstream("up1", failWith(503), `{"input_per_mtok":1,"output_per_mtok":1}`)
	up2 := e.addUpstream("up2", okChat, `{"input_per_mtok":100,"output_per_mtok":200}`)
	resp := e.do(e.server(), chatBody("team-default", ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("x-gw-provider"); got != "up2" {
		t.Errorf("x-gw-provider = %q, want up2", got)
	}
	if up1.calls.Load() != 1 || up2.calls.Load() != 1 {
		t.Errorf("calls up1=%d up2=%d", up1.calls.Load(), up2.calls.Load())
	}
	ev := e.events.next(t)
	if ev.Attempts != 2 || ev.Fallbacks != 1 || ev.ProviderSlug != "up2" {
		t.Errorf("event attempts=%d fallbacks=%d provider=%q", ev.Attempts, ev.Fallbacks, ev.ProviderSlug)
	}
	// 11 in + 7 out at the second target's price: 11*100e3 + 7*200e3 nano-USD.
	if want := int64(11*100_000 + 7*200_000); !ev.Priced || ev.CostNanoUSD != want {
		t.Errorf("cost = %d (priced %v), want %d from the served target's price", ev.CostNanoUSD, ev.Priced, want)
	}
}

func TestRouteRetrySameTarget(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"model":"up1/m","retry":{"attempts":2,"backoff":"none"}}`)
	var n atomic.Int32
	up := e.addUpstream("up1", func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			failWith(503)(w, r)
			return
		}
		okChat(w, r)
	})
	resp := e.do(e.server(), chatBody("team-default", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up.calls.Load() != 3 {
		t.Errorf("upstream calls = %d, want 3", up.calls.Load())
	}
	if ev := e.events.next(t); ev.Attempts != 3 || ev.Fallbacks != 0 {
		t.Errorf("attempts=%d fallbacks=%d", ev.Attempts, ev.Fallbacks)
	}
}

func TestRouteStreamFallsBackBeforeFirstByte(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`}`)
	e.addUpstream("up1", failWith(503))
	up2 := e.addUpstream("up2", streamOK)
	resp := e.do(e.server(), chatBody("team-default", `"stream":true`))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(body, "[DONE]") || strings.Contains(body, `"error"`) {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if up2.calls.Load() != 1 || resp.Header.Get("x-gw-provider") != "up2" {
		t.Errorf("up2 calls %d provider %q", up2.calls.Load(), resp.Header.Get("x-gw-provider"))
	}
}

// TestRouteStreamNoFallbackAfterFirstByte is the hard rule: once a byte has
// reached the client the stream is never retried or moved to another target.
func TestRouteStreamNoFallbackAfterFirstByte(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`,"retry":{"attempts":2}}`)
	up1 := e.addUpstream("up1", func(w http.ResponseWriter, _ *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("one"), chunkJSON("two"))
		panic(http.ErrAbortHandler) // the connection dies mid-stream
	})
	up2 := e.addUpstream("up2", streamOK)
	resp := e.do(e.server(), chatBody("team-default", `"stream":true`))
	body := readAll(t, resp.Body)
	if !strings.Contains(body, "one") || !strings.Contains(body, `"error"`) || strings.Contains(body, "[DONE]") {
		t.Errorf("body should hold the chunks and one error frame, no [DONE]: %s", body)
	}
	if strings.Count(body, `"error"`) != 1 {
		t.Errorf("want exactly one error frame: %s", body)
	}
	if up1.calls.Load() != 1 || up2.calls.Load() != 0 {
		t.Errorf("up1 calls %d (want 1), up2 calls %d (want 0)", up1.calls.Load(), up2.calls.Load())
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeStreamError || ev.Attempts != 1 {
		t.Errorf("outcome %s attempts %d", ev.Outcome, ev.Attempts)
	}
}

func TestRouteStreamIdleTimeout(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"model":"up1/m","stream_idle_timeout_ms":60}`)
	e.addUpstream("up1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		writeFrames(w, roleChunk)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	resp := e.do(e.server(), chatBody("team-default", `"stream":true`))
	body := readAll(t, resp.Body)
	if !strings.Contains(body, "upstream_timeout") || strings.Contains(body, "[DONE]") {
		t.Errorf("body = %s", body)
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeStreamError || ev.ErrorKind != "upstream_timeout" {
		t.Errorf("outcome %s kind %s", ev.Outcome, ev.ErrorKind)
	}
}

func blockUntilGone(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
	_ = w
}

func TestRoutePerAttemptTimeoutFallsBack(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"strategy":{"mode":"fallback"},"targets":[{"model":"up1/m","request_timeout_ms":50},{"model":"up2/m"}]}`)
	e.addUpstream("up1", blockUntilGone)
	e.addUpstream("up2", okChat)
	resp := e.do(e.server(), chatBody("team-default", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 || resp.Header.Get("x-gw-provider") != "up2" {
		t.Fatalf("status %d provider %q %s", resp.StatusCode, resp.Header.Get("x-gw-provider"), body)
	}
}

func TestRouteTimeoutAboveServerDefaultIsHonoured(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{opts: Options{RequestTimeout: 50 * time.Millisecond}})
	e.setAlias("team-default", e.setConfig("cfg", `{"model":"up1/m","request_timeout_ms":3000}`))
	e.addUpstream("up1", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond) // longer than the server default
		okChat(w, r)
	})
	resp := e.do(e.server(), chatBody("team-default", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
}

func TestRouteAliasToConfig(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"model":"up1/m"}`)
	up := e.addUpstream("up1", okChat)
	resp := e.do(e.server(), chatBody("team-default", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 || up.calls.Load() != 1 {
		t.Fatalf("status %d calls %d %s", resp.StatusCode, up.calls.Load(), body)
	}
	if !strings.Contains(up.lastBody(), `"model":"up-gpt"`) {
		t.Errorf("upstream body should carry the upstream id: %s", up.lastBody())
	}
}

func TestRouteKeyConfigAppliesToAnyModelName(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	up := e.addUpstream("up1", okChat)
	e.setKeyConfig(e.setConfig("key", `{"model":"up1/m"}`))
	resp := e.do(e.server(), chatBody("whatever-the-caller-typed", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 || up.calls.Load() != 1 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
}

func TestRouteConditionsOnMetadata(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"model":"up1/m","conditions":[{"if":{"metadata.env":"dev"},"then":{"model":"up2/m"}}]}`)
	up1, up2 := e.addUpstream("up1", okChat), e.addUpstream("up2", okChat)
	srv := e.server()
	for _, env := range []string{"dev", "prod"} {
		resp := e.do(srv, chatBody("team-default", ""), "x-gw-metadata", `{"env":"`+env+`"}`)
		_ = readAll(t, resp.Body)
	}
	if up1.calls.Load() != 1 || up2.calls.Load() != 1 {
		t.Errorf("up1=%d up2=%d, want 1 each", up1.calls.Load(), up2.calls.Load())
	}
}

func TestRouteLoadBalanceSplit(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"up1/m","weight":0.5},{"model":"up2/m","weight":0.5}]}`)
	up1, up2 := e.addUpstream("up1", okChat), e.addUpstream("up2", okChat)
	srv := e.server()
	for range 60 {
		_ = readAll(t, e.do(srv, chatBody("team-default", "")).Body)
	}
	if a, b := up1.calls.Load(), up2.calls.Load(); a < 10 || b < 10 || a+b != 60 {
		t.Errorf("split up1=%d up2=%d", a, b)
	}
}

func TestRouteDenyBehindAliasSkipsTarget(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`}`)
	up1, up2 := e.addUpstream("up1", okChat), e.addUpstream("up2", okChat)
	e.keyPolicy(`{"allow":["team-default"],"deny":["up1/*"]}`)
	resp := e.do(e.server(), chatBody("team-default", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up1.calls.Load() != 0 || up2.calls.Load() != 1 {
		t.Errorf("up1=%d up2=%d", up1.calls.Load(), up2.calls.Load())
	}
}

func TestRouteDenyAllTargets403(t *testing.T) {
	e := routeEnv(t, envOpts{now: frozenClock()}, fb2+`}`)
	up1, up2 := e.addUpstream("up1", okChat), e.addUpstream("up2", okChat)
	e.keyPolicy(`{"allow":["team-default"],"deny":["up1/*","up2/*"],"rate_limits":{"rpm":1}}`)
	srv := e.server()
	resp := e.do(srv, chatBody("team-default", ""))
	body := readAll(t, resp.Body)
	if ee := decodeErr(t, body); resp.StatusCode != 403 || ee.Error.Code != "model_denied" {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up1.calls.Load()+up2.calls.Load() != 0 {
		t.Error("a denied request reached an upstream")
	}
	// The 403 consumed no RPM token: an allowed request still passes the 1 rpm.
	e.keyPolicy(`{"allow":["team-default"],"deny":["up1/*"],"rate_limits":{"rpm":1}}`)
	if r := e.do(srv, chatBody("team-default", "")); r.StatusCode != 200 {
		t.Errorf("after the 403 the RPM token was gone: %d", r.StatusCode)
	} else {
		_ = readAll(t, r.Body)
	}
}

func TestRouteUnknownSlugAndNoSlashStill404(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	for _, m := range []string{"mock/nope", "nosuchname"} {
		resp := e.do(srv, chatBody(m, ""))
		body := readAll(t, resp.Body)
		if ee := decodeErr(t, body); resp.StatusCode != 404 || ee.Error.Code != "model_not_found" {
			t.Errorf("%s: %d %s", m, resp.StatusCode, body)
		}
	}
}

func TestRouteInvalidConfigFailsClosed500(t *testing.T) {
	e := routeEnv(t, envOpts{}, `{"model":"no-slash-leaf-SENTINEL-CFG-BODY"}`)
	up := e.addUpstream("up1", okChat)
	resp := e.do(e.server(), chatBody("team-default", ""))
	body := readAll(t, resp.Body)
	if ee := decodeErr(t, body); resp.StatusCode != 500 || ee.Error.Code != "config_invalid" || ee.Error.Type != "api_error" {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up.calls.Load() != 0 {
		t.Error("an invalid config reached an upstream")
	}
	if logs := e.logs.String(); strings.Contains(logs, "SENTINEL-CFG-BODY") || !strings.Contains(logs, "routing config invalid") {
		t.Errorf("logs must name the failure without the body: %s", logs)
	}
}

func TestRouteAdmissionPricesMostExpensiveTarget(t *testing.T) {
	bu := newBlocking()
	e := routeEnv(t, envOpts{pricing: testCatalog(t), now: frozenClock()}, fb2+`}`)
	e.addUpstream("up1", bu.handler(okChat), `{"input_per_mtok":1,"output_per_mtok":1}`)
	e.addUpstream("up2", okChat, `{"input_per_mtok":1000,"output_per_mtok":1000}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000_000, 0)
	srv := e.server()
	done := make(chan *reply, 1)
	go func() { done <- e.do(srv, chatBody("team-default", `"max_tokens":100`)) }()
	bu.waitArrival(t) // in flight on the cheap target, reservation held
	// 100 output tokens at the dear target alone are 100 * 1000 * 1000 nano-USD;
	// at the cheap target the whole reservation would be about 1000x smaller.
	if st := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); st.Reserved < 100*1000*1000 {
		t.Errorf("reserved %d nano-USD, want a reservation priced at the dearest target", st.Reserved)
	}
	close(bu.release)
	if resp := <-done; resp.StatusCode != 200 {
		t.Errorf("status %d", resp.StatusCode)
	} else {
		_ = readAll(t, resp.Body)
	}
}

func TestRouteRetriesAndFallbacksTakeOneRPMToken(t *testing.T) {
	e := routeEnv(t, envOpts{now: frozenClock()},
		`{"strategy":{"mode":"fallback"},"retry":{"attempts":1,"backoff":"none"},"targets":[{"model":"up1/m"},{"model":"up2/m"}]}`)
	e.addUpstream("up1", failWith(503))
	e.addUpstream("up2", okChat)
	e.keyPolicy(`{"rate_limits":{"rpm":2}}`)
	srv := e.server()

	resp := e.do(srv, chatBody("team-default", `"max_tokens":100`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if ev := e.events.next(t); ev.Attempts != 3 || ev.Fallbacks != 1 {
		t.Errorf("attempts %d fallbacks %d", ev.Attempts, ev.Fallbacks)
	}
	// Three upstream tries, one RPM token: the second client request still fits
	// rpm 2 and the third is refused.
	if r := e.do(srv, chatBody("team-default", `"max_tokens":100`)); r.StatusCode != 200 {
		t.Errorf("second request: %d", r.StatusCode)
	} else {
		_ = readAll(t, r.Body)
	}
	if r := e.do(srv, chatBody("team-default", `"max_tokens":100`)); r.StatusCode != 429 {
		t.Errorf("third request: %d, want 429 (rpm 2)", r.StatusCode)
	} else {
		_ = readAll(t, r.Body)
	}
}

func TestRouteAllAttemptsFailReleasesReservation(t *testing.T) {
	e := routeEnv(t, envOpts{pricing: testCatalog(t), now: frozenClock()}, fb2+`}`)
	e.addUpstream("up1", failWith(503))
	e.addUpstream("up2", failWith(503))
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000, 0)
	resp := e.do(e.server(), chatBody("team-default", `"max_tokens":100`))
	if body := readAll(t, resp.Body); resp.StatusCode != 502 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if st := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); st.Reserved != 0 || st.Spent != 0 {
		t.Errorf("budget after total failure = %+v, want nothing held", st)
	}
}

func TestRouteStrictClampAppliesToEveryAttempt(t *testing.T) {
	e := routeEnv(t, envOpts{pricing: testCatalog(t), now: frozenClock()}, fb2+`}`)
	up1, up2 := e.addUpstream("up1", failWith(503)), e.addUpstream("up2", usage3in1out)
	e.setPolicy(store.ScopeOrg, e.orgID, `{"budget_enforcement":"strict"}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000, 0)
	body := chatBody("team-default", `"max_tokens":5000`)
	resp := e.do(e.server(), body)
	if rb := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, rb)
	}
	for i, rec := range []*upstreamRecorder{up1, up2} {
		var sent struct {
			MaxTokens *int `json:"max_tokens"`
		}
		must(t, json.Unmarshal([]byte(rec.lastBody()), &sent))
		if sent.MaxTokens == nil || *sent.MaxTokens >= 5000 {
			t.Errorf("attempt %d saw max_tokens %v, want a clamp below 5000", i+1, sent.MaxTokens)
		}
	}
}

type downHealth struct{ down map[string]bool }

func (h downHealth) Allow(l *router.Leaf) bool { return !h.down[l.Slug] }
func (h downHealth) Admit(l *router.Leaf) bool { return h.Allow(l) }
func (downHealth) Report(*router.Leaf, error)  {}

func TestRouteCircuitOpenIs503NoAvailableTarget(t *testing.T) {
	e := routeEnv(t, envOpts{health: downHealth{map[string]bool{"up1/m": true}}}, `{"model":"up1/m"}`)
	up := e.addUpstream("up1", okChat)
	resp := e.do(e.server(), chatBody("team-default", ""))
	body := readAll(t, resp.Body)
	if ee := decodeErr(t, body); resp.StatusCode != 503 || ee.Error.Code != "no_available_target" {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if up.calls.Load() != 0 {
		t.Error("a circuit-open target was called")
	}
}

func TestRouteHotPathNoStoreAccess(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`}`)
	e.addUpstream("up1", failWith(503))
	e.addUpstream("up2", okChat)
	e.setKeyConfig(e.setConfig("key", `{"model":"up2/m"}`))
	srv := e.server()
	must(t, e.st.Close())
	if err := e.st.Ping(t.Context()); err == nil {
		t.Fatal("store still answers after Close")
	}
	resp := e.do(srv, chatBody("whatever", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("key-config request after store close: %d %s", resp.StatusCode, body)
	}
}

func TestRouteClientDisconnectDuringBackoff(t *testing.T) {
	e := routeEnv(t, envOpts{pricing: testCatalog(t), now: frozenClock()},
		`{"model":"up1/m","retry":{"attempts":2,"backoff":"fixed","delay_ms":30000,"max_delay_ms":30000}}`)
	e.addUpstream("up1", failWith(503))
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000, 0)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(150 * time.Millisecond) // the first attempt has failed; the router is backing off
		cancel()
	}()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.server().URL+"/v1/chat/completions", strings.NewReader(chatBody("team-default", `"max_tokens":50`)))
	req.Header.Set("Authorization", "Bearer "+e.token)
	if resp, err := http.DefaultClient.Do(req); err == nil { //nolint:bodyclose // closed by readAll
		_ = readAll(t, resp.Body)
	}
	ev := e.events.next(t)
	if ev.Outcome != telemetry.OutcomeClientClosed || ev.Attempts != 1 {
		t.Errorf("outcome %s attempts %d", ev.Outcome, ev.Attempts)
	}
	if st := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); st.Reserved != 0 {
		t.Errorf("reservation not released: %+v", st)
	}
}

func TestRouteLogsHaveNoBodiesOrSecrets(t *testing.T) {
	e := routeEnv(t, envOpts{}, fb2+`}`)
	e.addUpstream("up1", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"`+sentinelPrompt+` `+providerSecret+`"}}`, http.StatusServiceUnavailable)
	})
	e.addUpstream("up2", okChat)
	resp := e.do(e.server(), chatBody("team-default", ""))
	_ = readAll(t, resp.Body)
	_ = e.events.next(t)
	logs := e.logs.String()
	for _, s := range []string{sentinelPrompt, sentinelReply, providerSecret, e.token} {
		if strings.Contains(logs, s) {
			t.Errorf("logs leak %q", s)
		}
	}
	if !strings.Contains(logs, `"attempts":2`) || !strings.Contains(logs, `"fallbacks":1`) {
		t.Errorf("request log lacks attempts/fallbacks: %s", logs)
	}
}
