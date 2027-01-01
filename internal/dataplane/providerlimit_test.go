package dataplane

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

// limit stores the limits of provider slug, or of its credential when
// credential is not "", and publishes a snapshot.
func (e *env) limit(slug, credential string, l store.ProviderLimit) {
	e.t.Helper()
	_, p := provFor(e.t, e, slug)
	l.ProviderID, l.CredentialID = p.ID, credential
	_, err := e.st.SetProviderLimit(e.t.Context(), l)
	must(e.t, err)
	e.rebuild()
}

// otherKey is a second valid key of the org, with its own limit policy.
func (e *env) otherKey(policy string) string {
	e.t.Helper()
	gk, err := secrets.GenerateKey()
	must(e.t, err)
	k, err := e.st.CreateVirtualKey(e.t.Context(), store.VirtualKey{OrgID: e.orgID, Name: "second", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	must(e.t, err)
	_, err = e.st.UpsertPolicy(e.t.Context(), store.ScopeKey, k.ID, json.RawMessage(policy))
	must(e.t, err)
	e.rebuild()
	return gk.Plaintext.Reveal()
}

// wantProviderLimit checks a refusal is the provider's and never looks like
// the caller's own limit.
func wantProviderLimit(t *testing.T, resp *reply, out string) {
	t.Helper()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(out, "provider") {
		t.Fatalf("status %d %s, want the provider limit", resp.StatusCode, out)
	}
	for _, wrong := range []string{"insufficient_quota", "rate_limit_exceeded", "API key"} {
		if strings.Contains(out, wrong) {
			t.Errorf("the refusal reads as the caller's limit (%q): %s", wrong, out)
		}
	}
	if resp.Header.Get("x-gw-budget-exhausted") != "" {
		t.Error("the refusal carries the caller's budget header")
	}
}

func TestProviderLimitCountsEveryCaller(t *testing.T) {
	clk := newStepClock()
	e, _ := newChatEnv(t, okChat, envOpts{now: clk.Now})
	a := e.addUpstream("a", okChat)
	// A key whose policy sets no limit at all is still counted.
	open := e.otherKey(`{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`)
	e.limit("a", "", store.ProviderLimit{RPM: 2})
	srv := e.server()

	for _, token := range []string{e.token, open} {
		resp := e.doCtx(t.Context(), srv, token, chatBody("a/m", ""))
		if out := readAll(t, resp.Body); resp.StatusCode != 200 {
			t.Fatalf("status %d %s", resp.StatusCode, out)
		}
		e.events.next(t)
	}
	for _, token := range []string{e.token, open} {
		resp := e.doCtx(t.Context(), srv, token, chatBody("a/m", ""))
		out := readAll(t, resp.Body)
		wantProviderLimit(t, resp, out)
		if !strings.Contains(out, "provider_limit_exceeded") || resp.Header.Get("Retry-After") != "30" {
			t.Errorf("Retry-After %q body %s", resp.Header.Get("Retry-After"), out)
		}
		ev := e.events.next(t)
		if ev.LimitRejected || ev.ErrorKind != "provider_limit_exceeded" || ev.Attempts != 0 || ev.ProviderSlug != "a" {
			t.Errorf("event = %+v", ev)
		}
	}
	if a.calls.Load() != 2 {
		t.Errorf("upstream calls = %d, want 2", a.calls.Load())
	}
	// The Messages surface answers in its own shape.
	resp := e.doPath(srv, "POST", "/v1/messages", `{"model":"a/m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
	out := readAll(t, resp.Body)
	wantProviderLimit(t, resp, out)
	if !strings.Contains(out, `"type":"rate_limit_error"`) {
		t.Errorf("messages shape: %s", out)
	}
	clk.Advance(time.Minute)
	resp = e.do(srv, chatBody("a/m", ""))
	if out := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Errorf("after the window: %d %s", resp.StatusCode, out)
	}
}

func TestProviderKeyLimitSkipsAndReturns(t *testing.T) {
	pe := newPoolEnv(t, secretA, 1, secretB, 1)
	pe.limit("pool", pe.ids[secretA], store.ProviderLimit{RPM: 1})
	srv := pe.server()
	call := func(want int) {
		t.Helper()
		if code, out, _ := pe.call(srv); code != want {
			t.Fatalf("status %d %s, want %d", code, out, want)
		}
	}
	for range 5 {
		call(200)
	}
	if got := pe.seen(); count(got, secretA) != 1 || count(got, secretB) != 4 {
		t.Fatalf("a full key was used again: %d/%d", count(got, secretA), count(got, secretB))
	}
	pe.clk.Advance(time.Minute)
	call(200)
	call(200)
	if got := pe.seen(); count(got, secretA) != 2 {
		t.Errorf("the key did not return after its window: a=%d", count(got, secretA))
	}

	// With every key full the request is refused and the upstream not called.
	pe.limit("pool", pe.ids[secretB], store.ProviderLimit{RPM: 1})
	pe.clk.Advance(time.Minute)
	call(200)
	call(200)
	before := pe.up.calls.Load()
	resp := pe.do(srv, chatBody("pool/m", ""))
	out := readAll(t, resp.Body)
	wantProviderLimit(t, resp, out)
	if pe.up.calls.Load() != before || resp.Header.Get("Retry-After") == "" {
		t.Errorf("upstream called or no Retry-After: %s", out)
	}
}

func TestProviderLimitFallback(t *testing.T) {
	for name, body := range map[string]string{
		"fallback":    `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`,
		"loadbalance": `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m","weight":100},{"model":"b/m","weight":1e-9}]}`,
		"roundrobin":  `{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			a, b := e.addUpstream("a", streamOK), e.addUpstream("b", streamOK)
			e.setAlias("chain", e.setConfig("m", body))
			e.limit("a", "", store.ProviderLimit{RPM: 1})
			srv := e.server()
			for i := range 6 {
				resp := e.do(srv, chatBody("chain", `"stream":true`))
				if out := readAll(t, resp.Body); resp.StatusCode != 200 {
					t.Fatalf("request %d: status %d %s", i, resp.StatusCode, out)
				}
				if ev := e.events.next(t); ev.Attempts != 1 {
					t.Errorf("request %d: attempts = %d", i, ev.Attempts)
				}
			}
			if a.calls.Load() != 1 || b.calls.Load() != 5 {
				t.Errorf("calls a=%d b=%d, want 1 and 5", a.calls.Load(), b.calls.Load())
			}
		})
	}
}

// fallback moves on only as its on_status says.
func TestProviderLimitFallbackObeysOnStatus(t *testing.T) {
	for on, want := range map[string]int{"[500]": 429, "[429]": 200} {
		e, _ := newChatEnv(t, okChat, envOpts{})
		e.addUpstream("a", okChat)
		b := e.addUpstream("b", okChat)
		e.setAlias("chain", e.setConfig("m", `{"strategy":{"mode":"fallback","on_status_codes":`+on+`},"targets":[{"model":"a/m"},{"model":"b/m"}]}`))
		e.limit("a", "", store.ProviderLimit{RPM: 1})
		srv := e.server()
		_ = readAll(t, e.do(srv, chatBody("chain", "")).Body)
		resp := e.do(srv, chatBody("chain", ""))
		out := readAll(t, resp.Body)
		if resp.StatusCode != want {
			t.Errorf("on_status %s: %d %s, want %d", on, resp.StatusCode, out, want)
		}
		if want == 429 && b.calls.Load() != 0 {
			t.Errorf("on_status %s: b was called", on)
		}
	}
}

func TestProviderBudgetLimitConcurrent(t *testing.T) {
	var running atomic.Int32
	release := make(chan struct{})
	e, _ := newChatEnv(t, okChat, envOpts{})
	a := e.addUpstream("a", func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		<-release
		okChat(w, r)
	}, price)
	// Each request is estimated at a little over 1000 output tokens, about
	// 0.001 USD: three fit in 0.0035 USD and a fourth does not.
	e.limit("a", "", store.ProviderLimit{BudgetNanoUSD: 3_500_000, Period: store.PeriodTotal})
	srv := e.server()

	var wg sync.WaitGroup
	var ok, refused atomic.Int32
	for range 10 {
		wg.Go(func() {
			resp := e.do(srv, chatBody("a/m", `"max_tokens":1000`))
			_, _ = io.Copy(io.Discard, resp.Body)
			switch resp.StatusCode {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusTooManyRequests:
				refused.Add(1)
			}
		})
	}
	deadline := time.After(5 * time.Second)
	for running.Load()+refused.Load() < 10 {
		select {
		case <-deadline:
			t.Fatalf("running %d refused %d", running.Load(), refused.Load())
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	wg.Wait()
	if ok.Load() != 3 || refused.Load() != 7 || a.calls.Load() != 3 {
		t.Fatalf("ok %d refused %d calls %d, want 3, 7, 3", ok.Load(), refused.Load(), a.calls.Load())
	}
	_, p := provFor(t, e, "a")
	if u := e.adm.ProviderUsage(p.ID, p.Limit); u.SpentNanoUSD != 3*reply18k {
		t.Errorf("spent = %d, want %d: estimates settle to real usage", u.SpentNanoUSD, 3*reply18k)
	}
}

func TestProviderTokenLimitSettlesAndFailureRefunds(t *testing.T) {
	var fail atomic.Bool
	clk := newStepClock()
	e, _ := newChatEnv(t, okChat, envOpts{now: clk.Now})
	e.addUpstream("a", func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		okChat(w, r)
	})
	e.limit("a", "", store.ProviderLimit{TPM: 2000, RPM: 10})
	srv := e.server()
	send := func(want int) {
		t.Helper()
		resp := e.do(srv, chatBody("a/m", `"max_tokens":1000`))
		if out := readAll(t, resp.Body); resp.StatusCode != want {
			t.Fatalf("status %d %s, want %d", resp.StatusCode, out, want)
		}
	}
	usage := func() (int64, int64) {
		_, p := provFor(t, e, "a")
		u := e.adm.ProviderUsage(p.ID, p.Limit)
		return u.Requests, u.Tokens
	}
	send(200)
	if r, n := usage(); r != 1 || n != 18 {
		t.Errorf("usage = %d requests %d tokens, want 1 and 18", r, n)
	}
	fail.Store(true)
	send(502)
	if r, n := usage(); r != 2 || n != 18 {
		t.Errorf("after a failure: %d requests %d tokens, want 2 and 18", r, n)
	}
}

func TestProviderBudgetNeedsAPrice(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	a := e.addUpstream("a", okChat)
	e.limit("a", "", store.ProviderLimit{BudgetNanoUSD: 1e9, Period: store.PeriodDaily})
	resp := e.do(e.server(), chatBody("a/m", ""))
	if out := readAll(t, resp.Body); resp.StatusCode != 403 || !strings.Contains(out, "model_unpriced") || a.calls.Load() != 0 {
		t.Errorf("status %d %s", resp.StatusCode, out)
	}
}

// A provider without limits does no limit work.
func TestProviderWithoutLimitsIsNotLimited(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addUpstream("a", okChat)
	e.addUpstream("b", okChat)
	e.limit("a", "", store.ProviderLimit{RPM: 1})
	_, a := provFor(t, e, "a")
	_, b := provFor(t, e, "b")
	if !a.Limited || b.Limited || b.Limit != nil {
		t.Errorf("limited a=%v b=%v", a.Limited, b.Limited)
	}
	// All zero removes the limit again.
	e.limit("a", "", store.ProviderLimit{})
	if _, a = provFor(t, e, "a"); a.Limited {
		t.Error("a is still limited")
	}
}
