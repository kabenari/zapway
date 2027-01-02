package dataplane

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/headroom"
	"github.com/zapway/zapway/internal/requestlog"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/postgres/pgtest"
	"github.com/zapway/zapway/internal/telemetry"
)

const (
	headTwo = `{"strategy":{"mode":"headroom"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`
	priced  = `{"input_per_mtok":1,"output_per_mtok":1}`
)

// headroomChat sends n requests for alias x, each of which must succeed.
func headroomChat(t *testing.T, e *env, srv *httptest.Server, n int) {
	t.Helper()
	for range n {
		resp := e.do(srv, chatBody("x", ""))
		if out := readAll(t, resp.Body); resp.StatusCode != 200 {
			t.Fatalf("status %d %s", resp.StatusCode, out)
		}
		e.events.next(t)
	}
}

// As one target's limit fills, calls move to the other, and the caller never
// sees a 429.
func TestHeadroomMovesOffAFullTarget(t *testing.T) {
	clk := newStepClock()
	e, _ := newChatEnv(t, okChat, envOpts{now: clk.Now})
	a, b := e.addUpstream("a", okChat), e.addUpstream("b", okChat)
	e.limit("a", "", store.ProviderLimit{RPM: 3})
	e.limit("b", "", store.ProviderLimit{RPM: 20})
	e.setAlias("x", e.setConfig("x", headTwo))
	headroomChat(t, e, e.server(), 23)
	if a.calls.Load() != 3 || b.calls.Load() != 20 {
		t.Errorf("calls = %d and %d, want 3 and 20", a.calls.Load(), b.calls.Load())
	}
}

// The provider's own headers move the calls, in both forms.
func TestHeadroomFromReplyHeaders(t *testing.T) {
	for name, headers := range map[string][]string{
		"openai":    {"x-ratelimit-limit-requests", "100", "x-ratelimit-remaining-requests", "0", "x-ratelimit-reset-requests", "30s"},
		"anthropic": {"anthropic-ratelimit-tokens-limit", "100000", "anthropic-ratelimit-tokens-remaining", "10"},
	} {
		t.Run(name, func(t *testing.T) {
			clk := newStepClock()
			e, _ := newChatEnv(t, okChat, envOpts{now: clk.Now})
			a := e.addUpstream("a", func(w http.ResponseWriter, r *http.Request) {
				for i := 0; i < len(headers); i += 2 {
					w.Header().Set(headers[i], headers[i+1])
				}
				okChat(w, r)
			})
			b := e.addUpstream("b", okChat)
			e.setAlias("x", e.setConfig("x", headTwo))
			srv := e.server()
			headroomChat(t, e, srv, 40)
			// The first reply of a says it is full: one call, at most.
			if a.calls.Load() != 1 || b.calls.Load() != 39 {
				t.Errorf("calls = %d and %d, want 1 and 39", a.calls.Load(), b.calls.Load())
			}
		})
	}
}

// A config without the mode reads no reply headers and states no reason.
func TestNoHeadroomNoReason(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addUpstream("a", okChat)
	e.setAlias("x", e.setConfig("x", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m"}]}`))
	resp := e.do(e.server(), chatBody("x", ""))
	_ = readAll(t, resp.Body)
	if v, ok := resp.Header["X-Gw-Route-Reason"]; ok || e.events.next(t).RouteReason != "" {
		t.Errorf("reason = %v", v)
	}
}

// The reason is in the header and the event on every surface, and weights or
// room says which decided.
func TestHeadroomReasonOnEverySurface(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addUpstream("a", okChat)
	e.addUpstream("b", okChat)
	e.setAlias("x", e.setConfig("x", headTwo))
	srv := e.server()
	want := func(path, body, reason string) {
		t.Helper()
		resp := e.doPath(srv, http.MethodPost, path, body)
		out := readAll(t, resp.Body)
		ev := e.events.next(t)
		if resp.StatusCode != 200 || resp.Header.Get("x-gw-route-reason") != reason || ev.RouteReason != reason {
			t.Errorf("%s: %d header %q event %q, want %q: %s", path, resp.StatusCode, resp.Header.Get("x-gw-route-reason"), ev.RouteReason, reason, out)
		}
	}
	want("/v1/chat/completions", chatBody("x", ""), "weights")
	want("/v1/messages", `{"model":"x","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, "weights")
	e.limit("a", "", store.ProviderLimit{RPM: 1000})
	want("/v1/chat/completions", chatBody("x", ""), "room")
}

// The budget saver: used at or over the share, only when the key's lists permit
// it, priced alone, and no way past 100%.
func TestHeadroomBudgetSaver(t *testing.T) {
	const cfg = `{"strategy":{"mode":"headroom","saver":{"at_percent":80,"model":"cheap/m"}},"targets":[{"model":"a/m"}]}`
	for _, tc := range []struct {
		name   string
		policy string
		spent  int64
		// saver says the saver served; status is the reply's.
		saver  bool
		status int
	}{
		{"under the share", `{}`, 790_000_000, false, 200},
		{"at the share", `{}`, 800_000_000, true, 200},
		{"allowed by name", `{"allow":["x","cheap/m"]}`, 900_000_000, true, 200},
		{"not allowed the saver", `{"allow":["x","a/m"]}`, 900_000_000, false, 200},
		{"denied the saver", `{"deny":["cheap/*"]}`, 900_000_000, false, 200},
		{"budget spent", `{}`, 1_000_000_000, false, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			a := e.addUpstream("a", okChat, priced)
			cheap := e.addUpstream("cheap", okChat, priced)
			e.setAlias("x", e.setConfig("x", cfg))
			e.setPolicy(store.ScopeKey, e.keyID, tc.policy)
			e.setBudget(store.ScopeKey, e.keyID, store.PeriodTotal, 1_000_000_000, tc.spent)
			resp := e.do(e.server(), chatBody("x", ""))
			out := readAll(t, resp.Body)
			ev := e.events.next(t)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d %s", resp.StatusCode, out)
			}
			if tc.status != 200 {
				if a.calls.Load()+cheap.calls.Load() != 0 || !strings.Contains(out, "insufficient_quota") {
					t.Errorf("a spent budget got through: %s", out)
				}
				return
			}
			wantSaver := int32(0)
			reason := "weights"
			if tc.saver {
				wantSaver, reason = 1, "budget_saver"
			}
			if cheap.calls.Load() != wantSaver || a.calls.Load() != 1-wantSaver {
				t.Errorf("calls a=%d cheap=%d", a.calls.Load(), cheap.calls.Load())
			}
			if resp.Header.Get("x-gw-route-reason") != reason || ev.RouteReason != reason {
				t.Errorf("reason header %q event %q, want %q", resp.Header.Get("x-gw-route-reason"), ev.RouteReason, reason)
			}
		})
	}
}

// 200 calls in flight at once spread over two equal targets and stay inside
// each one's limit.
func TestHeadroomConcurrent(t *testing.T) {
	const calls, rpm = 200, 140
	clk := newStepClock()
	gate := make(chan struct{})
	var arrived atomic.Int32
	// Every upstream call waits until all have arrived, so all are in flight.
	hold := func(w http.ResponseWriter, r *http.Request) {
		if arrived.Add(1) == calls {
			close(gate)
		}
		<-gate
		okChat(w, r)
	}
	e, _ := newChatEnv(t, okChat, envOpts{now: clk.Now})
	a, b := e.addUpstream("a", hold), e.addUpstream("b", hold)
	e.limit("a", "", store.ProviderLimit{RPM: rpm})
	e.limit("b", "", store.ProviderLimit{RPM: rpm})
	e.setAlias("x", e.setConfig("x", headTwo))
	e.setPolicy(store.ScopeKey, e.keyID, `{"rate_limits":{"max_parallel":0}}`)
	srv := e.server()
	var wg sync.WaitGroup
	var failed atomic.Int32
	for range calls {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(chatBody("x", "")))
			if err != nil {
				failed.Add(1)
				return
			}
			req.Header.Set("Authorization", "Bearer "+e.token)
			resp, err := srv.Client().Do(req)
			if err != nil {
				failed.Add(1)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				failed.Add(1)
			}
		})
	}
	wg.Wait()
	na, nb := a.calls.Load(), b.calls.Load()
	if failed.Load() != 0 || na+nb != calls || max(na, nb) > calls*65/100 || max(na, nb) > rpm {
		t.Errorf("failed %d, split %d and %d", failed.Load(), na, nb)
	}
}

// A headroom config with limits, a budget and a saver is routed with the store
// closed: a pick reads memory only.
func TestHeadroomNoStoreAccess(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addUpstream("a", okChat, priced)
	e.addUpstream("cheap", okChat, priced)
	e.limit("a", "", store.ProviderLimit{RPM: 100})
	e.setAlias("x", e.setConfig("x", `{"strategy":{"mode":"headroom","saver":{"at_percent":50,"model":"cheap/m"}},"targets":[{"model":"a/m"}]}`))
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodTotal, 1_000_000_000, 10)
	srv := e.server()
	must(t, e.st.Close())
	headroomChat(t, e, srv, 3)
}

// A commitment decides: the reason is in the header of a plain and of a
// streamed reply, in the event and in the request log.
func TestHeadroomCommitmentReason(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	a := e.addUpstream("a", okChat)
	var calls atomic.Int32
	b := e.addUpstream("b", func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			sseFrames(w, roleChunk, chunkJSON("ok"), finishChunk, usageChunk, "[DONE]")
			return
		}
		okChat(w, r)
	})
	e.setAlias("x", e.setConfig("x", headTwo))
	e.setPolicy(store.ScopeKey, e.keyID, `{"tracing":true}`)
	_, p := provFor(t, e, "b")
	_, err := e.st.SetProviderCommitment(t.Context(), store.ProviderCommitment{ProviderID: p.ID, Kind: store.CommitmentCredit,
		AmountNanoUSD: 1_000_000_000, StartsAt: time.Now().Add(-time.Hour), EndsAt: time.Now().Add(time.Hour)})
	must(t, err)
	head := headroom.New(headroom.Options{Limits: e.adm, Store: e.st})
	must(t, head.Refresh(t.Context()))
	e.handler = NewHandler(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm, Headroom: head})
	srv := e.server()

	var ev telemetry.Event
	for _, extra := range []string{"", `"stream":true`} {
		resp := e.do(srv, chatBody("x", extra))
		out := readAll(t, resp.Body)
		ev = e.events.next(t)
		if resp.StatusCode != 200 || resp.Header.Get("x-gw-route-reason") != "commitment" || ev.RouteReason != "commitment" {
			t.Errorf("%q: %d header %q event %q: %s", extra, resp.StatusCode, resp.Header.Get("x-gw-route-reason"), ev.RouteReason, out)
		}
	}
	if a.calls.Load() != 0 || b.calls.Load() != 2 {
		t.Errorf("calls = %d and %d", a.calls.Load(), b.calls.Load())
	}

	t.Run("request log", func(t *testing.T) {
		if ev.Trace == nil {
			t.Fatal("the event carries no trace")
		}
		sink, err := requestlog.Open(t.Context(), requestlog.Options{DSN: pgtest.DSN(t), Retention: 48 * time.Hour})
		must(t, err)
		t.Cleanup(func() { _ = sink.Close() })
		must(t, sink.WriteTraces(t.Context(), []telemetry.Event{ev}))
		rec, err := sink.Get(t.Context(), ev.OrgID, ev.TraceID)
		must(t, err)
		if rec.RouteReason != "commitment" {
			t.Errorf("record reason = %q", rec.RouteReason)
		}
	})
}
