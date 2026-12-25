package dataplane

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// frozenClock returns a clock that never moves, so token buckets do not refill
// between requests.
func frozenClock() func() time.Time {
	t := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return t }
}

// pricedEnv is a priced env with a frozen clock: 1000 nano-USD per input
// token and 2000 per output token.
func pricedAdmissionEnv(t *testing.T, h http.HandlerFunc) (*env, *upstreamRecorder) {
	t.Helper()
	return newChatEnv(t, h, envOpts{pricing: testCatalog(t), now: frozenClock()})
}

type errEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

func decodeErr(t *testing.T, body string) errEnvelope {
	t.Helper()
	var ee errEnvelope
	if err := json.Unmarshal([]byte(body), &ee); err != nil {
		t.Fatalf("error body %q: %v", body, err)
	}
	return ee
}

func (e *env) keyPolicy(body string) { e.setPolicy(store.ScopeKey, e.keyID, body) }

// blockingUpstream answers okChat-style responses only after release is
// closed, and signals each arrival on arrived.
type blockingUpstream struct {
	arrived chan struct{}
	release chan struct{}
}

func newBlocking() *blockingUpstream {
	return &blockingUpstream{arrived: make(chan struct{}, 16), release: make(chan struct{})}
}

func (b *blockingUpstream) handler(inner http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b.arrived <- struct{}{}
		select {
		case <-b.release:
		case <-r.Context().Done():
			return
		}
		inner(w, r)
	}
}

func (b *blockingUpstream) waitArrival(t *testing.T) {
	t.Helper()
	select {
	case <-b.arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never reached the upstream")
	}
}

func TestChatRPMLimitIs429(t *testing.T) {
	e, up := newChatEnv(t, okChat, envOpts{now: frozenClock()})
	e.keyPolicy(`{"rate_limits":{"rpm":2}}`)
	srv := e.server()

	for i := range 2 {
		resp := e.do(srv, chatBody("mock/gpt-test", ""))
		if body := readAll(t, resp.Body); resp.StatusCode != 200 {
			t.Fatalf("request %d: %d %s", i, resp.StatusCode, body)
		}
	}
	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 429 {
		t.Fatalf("third request: %d %s, want 429", resp.StatusCode, body)
	}
	ee := decodeErr(t, body)
	if ee.Error.Code != "rate_limit_exceeded" || ee.Error.Type != "requests" {
		t.Errorf("error = %+v", ee.Error)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" || ra == "0" {
		t.Errorf("Retry-After = %q", ra)
	}
	if got := up.calls.Load(); got != 2 {
		t.Errorf("upstream called %d times, want 2", got)
	}
	var last telemetry.Event
	for range 3 {
		last = e.events.next(t)
	}
	if last.ErrorKind != "rate_limit_exceeded" || last.Status != 429 {
		t.Errorf("event = kind %q status %d", last.ErrorKind, last.Status)
	}
}

func TestChatTPMLimitIs429(t *testing.T) {
	bu := newBlocking()
	e, up := newChatEnv(t, bu.handler(okChat), envOpts{now: frozenClock()})
	e.keyPolicy(`{"rate_limits":{"tpm":100}}`)
	srv := e.server()

	// The first request reserves 100 tokens (clamped to the bucket) and stays
	// in flight, so the second finds the bucket empty.
	var first *reply
	var wg sync.WaitGroup
	wg.Go(func() { first = e.do(srv, chatBody("mock/gpt-test", `"max_tokens":50`)) })
	bu.waitArrival(t)

	resp := e.do(srv, chatBody("mock/gpt-test", `"max_tokens":50`))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 429 {
		t.Fatalf("second request: %d %s, want 429", resp.StatusCode, body)
	}
	if ee := decodeErr(t, body); ee.Error.Type != "tokens" || ee.Error.Code != "rate_limit_exceeded" {
		t.Errorf("error = %+v", ee.Error)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	close(bu.release)
	wg.Wait()
	if first.StatusCode != 200 {
		t.Errorf("first request: %d", first.StatusCode)
	}
	_ = readAll(t, first.Body)
	if got := up.calls.Load(); got != 1 {
		t.Errorf("upstream called %d times, want 1", got)
	}
}

func TestChatBudgetExhaustedSoft(t *testing.T) {
	e, up := pricedAdmissionEnv(t, usage3in1out)
	// Just above zero: the first request is admitted, then settles 5000 nano.
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1000, 0)
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", `"max_tokens":10`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("first request: %d %s", resp.StatusCode, body)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Spent != costFor3In1Out || got.Reserved != 0 {
		t.Fatalf("budget = %+v, want spent %d (past the limit) and nothing reserved", got, costFor3In1Out)
	}

	resp = e.do(srv, chatBody("mock/gpt-test", `"max_tokens":10`))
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
	if got := up.calls.Load(); got != 1 {
		t.Errorf("upstream called %d times, want 1", got)
	}
}

func TestChatBudgetScopeHeader(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope store.ScopeType
		id    func(*env) string
	}{
		{"team", store.ScopeTeam, func(e *env) string { return e.teamID }},
		{"org", store.ScopeOrg, func(e *env) string { return e.orgID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, up := pricedAdmissionEnv(t, usage3in1out)
			e.setBudget(tc.scope, tc.id(e), store.PeriodDaily, 0, 0) // blocks everything
			resp := e.do(e.server(), chatBody("mock/gpt-test", ""))
			body := readAll(t, resp.Body)
			if resp.StatusCode != 429 || resp.Header.Get("x-gw-budget-exhausted") != tc.name {
				t.Fatalf("%d, header %q, body %s", resp.StatusCode, resp.Header.Get("x-gw-budget-exhausted"), body)
			}
			if !strings.Contains(body, "daily") || strings.Contains(body, e.keyID) || strings.Contains(body, tc.id(e)) {
				t.Errorf("message = %s: must name the period, never an id", body)
			}
			if up.calls.Load() != 0 {
				t.Error("the upstream was called")
			}
		})
	}
}

func TestChatBudgetReservationChargesEveryScope(t *testing.T) {
	bu := newBlocking()
	e, _ := pricedAdmissionEnv(t, bu.handler(usage3in1out))
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	e.setBudget(store.ScopeTeam, e.teamID, store.PeriodMonthly, 1<<40, 0)
	e.setBudget(store.ScopeOrg, e.orgID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	var resp *reply
	var wg sync.WaitGroup
	wg.Go(func() { resp = e.do(srv, chatBody("mock/gpt-test", `"max_tokens":100`)) })
	bu.waitArrival(t)

	var reserved int64
	for _, sc := range []struct {
		s  store.ScopeType
		id string
	}{{store.ScopeKey, e.keyID}, {store.ScopeTeam, e.teamID}, {store.ScopeOrg, e.orgID}} {
		got := e.budget(sc.s, sc.id, store.PeriodMonthly)
		if got.Reserved <= 0 || got.Spent != 0 {
			t.Errorf("%s mid-request = %+v, want a reservation and no spend", sc.s, got)
		}
		if reserved != 0 && got.Reserved != reserved {
			t.Errorf("scopes reserved different amounts: %d vs %d", got.Reserved, reserved)
		}
		reserved = got.Reserved
	}
	close(bu.release)
	wg.Wait()
	_ = readAll(t, resp.Body)
	_ = e.events.next(t)
	for _, s := range []store.ScopeType{store.ScopeKey, store.ScopeTeam, store.ScopeOrg} {
		id := map[store.ScopeType]string{store.ScopeKey: e.keyID, store.ScopeTeam: e.teamID, store.ScopeOrg: e.orgID}[s]
		if got := e.budget(s, id, store.PeriodMonthly); got.Reserved != 0 || got.Spent != costFor3In1Out {
			t.Errorf("%s after settle = %+v", s, got)
		}
	}
}

// expectedClamp is the largest output the key budget can pay for in strict
// mode: the reservation must leave the balance above zero.
func expectedClamp(t *testing.T, body string, limit int64) int {
	t.Helper()
	var req canonical.ChatRequest
	must(t, json.Unmarshal([]byte(body), &req))
	in := int64(estimateTokens(len(canonical.ViewFromChat(&req).Text())))
	// cost = in*1000 + out*2000 < limit
	return int((limit - 1 - in*1000) / 2000)
}

func TestChatStrictClampsMaxTokens(t *testing.T) {
	e, up := pricedAdmissionEnv(t, usage3in1out)
	e.setPolicy(store.ScopeOrg, e.orgID, `{"budget_enforcement":"strict"}`)
	const limit = 1_000_000
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, limit, 0)
	srv := e.server()

	body := chatBody("mock/gpt-test", `"max_tokens":5000`)
	want := expectedClamp(t, body, limit)
	if want < 256 || want >= 5000 {
		t.Fatalf("test setup: clamp %d outside [256, 5000)", want)
	}
	resp := e.do(srv, body)
	if rb := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, rb)
	}
	if got := resp.Header.Get("x-gw-warning"); got != "max_tokens_clamped" {
		t.Errorf("x-gw-warning = %q", got)
	}
	var sent struct {
		MaxTokens *int `json:"max_tokens"`
	}
	must(t, json.Unmarshal([]byte(up.lastBody()), &sent))
	if sent.MaxTokens == nil || *sent.MaxTokens != want {
		t.Errorf("upstream saw max_tokens %v, want %d", sent.MaxTokens, want)
	}
}

// TestApplyClamp pins which field the clamp writes (the adapter then maps it to
// its own wire field) and that it never writes through the caller's pointer.
func TestApplyClamp(t *testing.T) {
	n5000, n4000 := 5000, 4000
	for _, tc := range []struct {
		name         string
		req          canonical.ChatRequest
		wantMax      bool // max_tokens set on the copy
		wantMaxCompl bool // max_completion_tokens set on the copy
	}{
		{"max_tokens request", canonical.ChatRequest{MaxTokens: &n5000}, true, false},
		{"max_completion_tokens request", canonical.ChatRequest{MaxCompletionTokens: &n5000}, false, true},
		{"both set: the completion field wins", canonical.ChatRequest{MaxTokens: &n4000, MaxCompletionTokens: &n5000}, false, true},
		{"neither set", canonical.ChatRequest{}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := tc.req // the shallow copy the adapter receives
			applyClamp(&up, &tc.req, 300)
			if tc.wantMax != (up.MaxTokens != nil && *up.MaxTokens == 300) {
				t.Errorf("max_tokens = %v", up.MaxTokens)
			}
			if tc.wantMaxCompl != (up.MaxCompletionTokens != nil && *up.MaxCompletionTokens == 300) {
				t.Errorf("max_completion_tokens = %v", up.MaxCompletionTokens)
			}
			for _, p := range []*int{tc.req.MaxTokens, tc.req.MaxCompletionTokens} {
				if p != nil && (*p == 300) {
					t.Error("the caller's request was mutated through a shared pointer")
				}
			}
		})
	}
}

func TestChatStrictClampWithMaxCompletionTokens(t *testing.T) {
	e, up := pricedAdmissionEnv(t, usage3in1out)
	e.setPolicy(store.ScopeOrg, e.orgID, `{"budget_enforcement":"strict"}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000, 0)
	resp := e.do(e.server(), chatBody("mock/gpt-test", `"max_completion_tokens":5000`))
	_ = readAll(t, resp.Body)
	var sent struct {
		MaxTokens           *int `json:"max_tokens"`
		MaxCompletionTokens *int `json:"max_completion_tokens"`
	}
	must(t, json.Unmarshal([]byte(up.lastBody()), &sent))
	got := sent.MaxCompletionTokens
	if got == nil {
		got = sent.MaxTokens // the adapter maps the limit to its own wire field
	}
	if got == nil || *got >= 5000 || *got < 256 {
		t.Errorf("upstream saw %+v, want a clamped output limit", sent)
	}
}

func TestChatStrictRejectsBelowFloor(t *testing.T) {
	e, up := pricedAdmissionEnv(t, usage3in1out)
	e.setPolicy(store.ScopeOrg, e.orgID, `{"budget_enforcement":"strict"}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 300_000, 0) // ~150 output tokens
	resp := e.do(e.server(), chatBody("mock/gpt-test", `"max_tokens":5000`))
	body := readAll(t, resp.Body)
	if resp.StatusCode != 429 {
		t.Fatalf("status %d %s, want 429", resp.StatusCode, body)
	}
	ee := decodeErr(t, body)
	if ee.Error.Code != "insufficient_quota" || !strings.Contains(ee.Error.Message, "minimum is 256") {
		t.Errorf("error = %+v", ee.Error)
	}
	if resp.Header.Get("x-gw-budget-exhausted") != "key" {
		t.Errorf("x-gw-budget-exhausted = %q", resp.Header.Get("x-gw-budget-exhausted"))
	}
	if up.calls.Load() != 0 {
		t.Error("the upstream was called")
	}
}

func TestChatNonStreamSettlesActualCost(t *testing.T) {
	e, _ := pricedAdmissionEnv(t, usage3in1out)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	resp := e.do(e.server(), chatBody("mock/gpt-test", ""))
	_ = readAll(t, resp.Body)
	ev := e.events.next(t)
	got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly)
	if ev.CostNanoUSD != costFor3In1Out || got.Spent != ev.CostNanoUSD || got.Reserved != 0 {
		t.Errorf("event cost %d, budget %+v", ev.CostNanoUSD, got)
	}
}

func TestChatStreamEndSettlesActualCost(t *testing.T) {
	e, _ := pricedAdmissionEnv(t, usage3in1out)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	resp := e.do(e.server(), chatBody("mock/gpt-test", `"stream":true`))
	if body := readAll(t, resp.Body); !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream body %s", body)
	}
	ev := e.events.next(t)
	got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly)
	if ev.CostNanoUSD != costFor3In1Out || got.Spent != ev.CostNanoUSD || got.Reserved != 0 {
		t.Errorf("event cost %d, budget %+v", ev.CostNanoUSD, got)
	}
}

// TestChatStreamDisconnectSettlesPartial is the item's disconnect settlement:
// the client leaves mid-stream, and the ticket settles at the tokens counted so
// far instead of keeping the whole reservation.
func TestChatStreamDisconnectSettlesPartial(t *testing.T) {
	e, _ := pricedAdmissionEnv(t, func(w http.ResponseWriter, r *http.Request) {
		sseFrames(w, roleChunk, chunkJSON("Hello partial output"))
		<-r.Context().Done()
	})
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	ctx, cancel := context.WithCancel(t.Context())
	resp := e.doCtx(ctx, srv, e.token, chatBody("mock/gpt-test", `"stream":true`))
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
		t.Fatalf("event = outcome %s, usage source %s", ev.Outcome, ev.UsageSource)
	}
	got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly)
	// The full reservation would be about 4096 output tokens (>= 8M nano-USD).
	if got.Spent <= 0 || got.Spent != ev.CostNanoUSD || got.Spent >= 1_000_000 || got.Reserved != 0 {
		t.Errorf("budget = %+v, event cost %d: want the partial cost settled and the reservation gone", got, ev.CostNanoUSD)
	}
}

func TestChatUpstreamErrorReleasesReservation(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	e, _ := pricedAdmissionEnv(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		usage3in1out(w, r)
	})
	e.keyPolicy(`{"rate_limits":{"rpm":1,"tpm":1000}}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	resp := e.do(srv, chatBody("mock/gpt-test", `"max_tokens":900`))
	if body := readAll(t, resp.Body); resp.StatusCode < 500 {
		t.Fatalf("first request: %d %s, want an upstream failure", resp.StatusCode, body)
	}
	_ = e.events.next(t)
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Reserved != 0 || got.Spent != 0 {
		t.Fatalf("budget = %+v after an upstream error", got)
	}
	// RPM 1 and nearly all of TPM 1000 are needed again: both were refunded.
	resp = e.do(srv, chatBody("mock/gpt-test", `"max_tokens":900`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("second request: %d %s; the failed one kept its rate tokens", resp.StatusCode, body)
	}
}

func TestChatNonStreamClientDisconnectReleases(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	arrived := make(chan struct{}, 1)
	e, _ := pricedAdmissionEnv(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			arrived <- struct{}{}
			<-r.Context().Done()
			return
		}
		usage3in1out(w, r)
	})
	e.keyPolicy(`{"rate_limits":{"rpm":1}}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(chatBody("mock/gpt-test", "")))
		req.Header.Set("Authorization", "Bearer "+e.token)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeClientClosed {
		t.Fatalf("outcome = %s", ev.Outcome)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Reserved != 0 || got.Spent != 0 {
		t.Errorf("budget = %+v, want everything released", got)
	}
	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Errorf("after the disconnect: %d %s; the RPM token was not refunded", resp.StatusCode, body)
	}
}

func TestChatRejectedRequestsDoNotConsumeQuota(t *testing.T) {
	e, _ := pricedAdmissionEnv(t, usage3in1out)
	e.keyPolicy(`{"rate_limits":{"rpm":1},"deny":["mock/disabled-model"]}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	srv := e.server()

	cases := []struct {
		name   string
		token  string
		body   string
		status int
	}{
		{"401", "sk-wrong", chatBody("mock/gpt-test", ""), 401},
		{"400", e.token, `{"model":"mock/gpt-test"}`, 400},
		{"403", e.token, chatBody("mock/disabled-model", ""), 403},
		{"404", e.token, chatBody("mock/nope", ""), 404},
	}
	for _, tc := range cases {
		resp := e.doCtx(t.Context(), srv, tc.token, tc.body)
		if body := readAll(t, resp.Body); resp.StatusCode != tc.status {
			t.Fatalf("%s: status %d %s", tc.name, resp.StatusCode, body)
		}
	}
	if s, ok := e.adm.BudgetState(store.ScopeKey, e.keyID, store.PeriodMonthly); ok && (s.Reserved != 0 || s.Spent != 0) {
		t.Errorf("budget = %+v after rejected requests", s)
	}
	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("the one allowed request: %d %s; a rejected request consumed the RPM token", resp.StatusCode, body)
	}
}

func TestChatBudgetChangeAppliesAfterRebuild(t *testing.T) {
	e, _ := pricedAdmissionEnv(t, usage3in1out)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1000, 0)
	srv := e.server()
	for want := range []int{200, 429} {
		resp := e.do(srv, chatBody("mock/gpt-test", `"max_tokens":10`))
		_ = readAll(t, resp.Body)
		if resp.StatusCode != []int{200, 429}[want] {
			t.Fatalf("request %d: %d", want, resp.StatusCode)
		}
	}
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000, 0) // raises the limit; the store keeps spent
	resp := e.do(srv, chatBody("mock/gpt-test", `"max_tokens":10`))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("after raising the limit: %d %s", resp.StatusCode, body)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Limit != 1_000_000 || got.Spent != 2*costFor3In1Out {
		t.Errorf("budget = %+v, want the new limit and the carried spend", got)
	}
}

func TestChatNoLimitsNoBudgetsIsOpen(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	for range 20 {
		resp := e.do(srv, chatBody("mock/gpt-test", ""))
		if body := readAll(t, resp.Body); resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
}
