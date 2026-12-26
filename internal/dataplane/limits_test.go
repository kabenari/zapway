package dataplane

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/store"
)

const (
	fullBudgetless = `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0}}`
	messagesBody   = `{"model":"nat/m","max_tokens":10,"messages":[{"role":"user","content":"go"}]}`
)

// do403 asserts one request is refused with 403 and, on the OpenAI shape, code.
func do403(t *testing.T, e *env, srv *httptest.Server, method, path, body, code string) {
	t.Helper()
	resp := e.doPath(srv, method, path, body)
	got := readAll(t, resp.Body)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("%s: %d %s, want 403", path, resp.StatusCode, got)
	}
	if path != "/v1/messages" && errCode(t, got) != code {
		t.Errorf("%s: body %s, want code %s", path, got, code)
	}
}

func TestKeyWithoutCompleteLimitsIsRefused(t *testing.T) {
	policies := map[string]string{
		"empty":                `{}`,
		"no allow":             `{"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`,
		"no rpm":               `{"allow":["*"],"rate_limits":{"tpm":0},"unlimited_budget":true}`,
		"no tpm":               `{"allow":["*"],"rate_limits":{"rpm":0},"unlimited_budget":true}`,
		"no budget statement":  fullBudgetless,
		"unlimited is not set": `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":false}`,
	}
	for name, body := range policies {
		t.Run(name, func(t *testing.T) {
			e, up, native := nativeEnv(t, "anthropic", messageReply)
			e.setRawPolicy(store.ScopeKey, e.keyID, body)
			srv := e.server()
			do403(t, e, srv, http.MethodPost, "/v1/chat/completions", chatBody("mock/gpt-test", ""), "key_limits_missing")
			do403(t, e, srv, http.MethodPost, "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, ""), "key_limits_missing")
			do403(t, e, srv, http.MethodGet, "/v1/models", "", "key_limits_missing")
			surfaces := surfaceServer(e, nil)
			do403(t, e, surfaces, http.MethodPost, "/v1/messages", messagesBody, "key_limits_missing")
			do403(t, e, surfaces, http.MethodPost, "/v1/responses", `{"model":"nat/m","input":"go"}`, "key_limits_missing")
			if up.calls.Load() != 0 || native.calls.Load() != 0 {
				t.Errorf("upstream calls = %d, native = %d, want 0", up.calls.Load(), native.calls.Load())
			}
		})
	}
}

func TestPlaygroundRefusesKeyWithoutLimits(t *testing.T) {
	e, up, g := playgroundEnv(t, usage3in1out)
	e.setRawPolicy(store.ScopeKey, e.keyID, `{}`)
	w, ev := runPlay(t, e, g, e.playgroundRequest(e.keyID, "", "mock/gpt-test"))
	if w.Code != http.StatusForbidden || ev.ErrorKind != "key_limits_missing" || up.calls.Load() != 0 {
		t.Fatalf("%d %s calls=%d", w.Code, w.Body, up.calls.Load())
	}
}

func TestKeyCannotWidenOrgOrTeamLimits(t *testing.T) {
	const wide = `{"allow":["*"],"rate_limits":{"rpm":1000,"tpm":1000000},"budget_enforcement":"soft"}`
	for _, scope := range []store.ScopeType{store.ScopeOrg, store.ScopeTeam} {
		t.Run(string(scope), func(t *testing.T) {
			e, up := newChatEnv(t, okChat, envOpts{pricing: testCatalog(t), now: frozenClock()})
			id := map[store.ScopeType]string{store.ScopeOrg: e.orgID, store.ScopeTeam: e.teamID}[scope]
			e.setPolicy(scope, id, `{"allow":["mock/*"],"rate_limits":{"rpm":1}}`)
			e.setPolicy(store.ScopeKey, e.keyID, wide)
			wantIDs(t, listModels(t, e), "mock/gpt-test")
			srv := e.server()
			do403(t, e, srv, http.MethodPost, "/v1/chat/completions", chatBody("local/llama", ""), "model_not_allowed")
			for _, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
				resp := e.do(srv, chatBody("mock/gpt-test", ""))
				if body := readAll(t, resp.Body); resp.StatusCode != want {
					t.Fatalf("%d %s, want %d", resp.StatusCode, body, want)
				}
			}
			if up.calls.Load() != 1 {
				t.Errorf("upstream calls = %d, want 1", up.calls.Load())
			}
		})
		t.Run(string(scope)+" tpm and strict", func(t *testing.T) {
			e, up := newChatEnv(t, okChat, envOpts{pricing: testCatalog(t), now: frozenClock()})
			id := map[store.ScopeType]string{store.ScopeOrg: e.orgID, store.ScopeTeam: e.teamID}[scope]
			e.setPolicy(scope, id, `{"rate_limits":{"tpm":100},"budget_enforcement":"strict"}`)
			e.setPolicy(store.ScopeKey, e.keyID, wide)
			eff, err := resolveKey(e)
			must(t, err)
			if eff.TPM() != 100 || eff.Enforcement() != "strict" {
				t.Errorf("tpm = %d enforcement = %s, want 100 strict", eff.TPM(), eff.Enforcement())
			}
			srv := e.server()
			for _, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
				resp := e.do(srv, chatBody("mock/gpt-test", `"max_tokens":500`))
				if body := readAll(t, resp.Body); resp.StatusCode != want {
					t.Fatalf("%d %s, want %d", resp.StatusCode, body, want)
				}
			}
			if up.calls.Load() != 1 {
				t.Errorf("upstream calls = %d, want 1", up.calls.Load())
			}
		})
	}
}

func TestOutputAndChoiceCaps(t *testing.T) {
	const big = "4611686018427387904" // 2^62
	e, up, native := nativeEnv(t, "anthropic", messageReply)
	srv, surfaces := e.server(), surfaceServer(e, nil)
	bad := []struct{ path, body string }{
		{"/v1/chat/completions", chatBody("mock/gpt-test", `"n":4,"max_tokens":`+big)},
		{"/v1/chat/completions", chatBody("mock/gpt-test", `"n":129`)},
		{"/v1/chat/completions", chatBody("mock/gpt-test", `"max_tokens":0`)},
		{"/v1/chat/completions", chatBody("mock/gpt-test", `"max_tokens":1000001`)},
		{"/v1/chat/completions", chatBody("mock/gpt-test", `"max_completion_tokens":10,"max_tokens":`+big)},
		{"/v1/messages", `{"model":"nat/m","max_tokens":` + big + `,"messages":[{"role":"user","content":"go"}]}`},
		{"/v1/messages", `{"model":"nat/m","max_tokens":10,"max_output_tokens":` + big + `,"messages":[{"role":"user","content":"go"}]}`},
		{"/v1/responses", `{"model":"nat/m","input":"go","max_output_tokens":` + big + `}`},
		{"/v1/responses", `{"model":"nat/m","input":"go","max_output_tokens":0}`},
	}
	for _, tc := range bad {
		s := srv
		if tc.path != "/v1/chat/completions" {
			s = surfaces
		}
		resp := e.doPath(s, http.MethodPost, tc.path, tc.body)
		if got := readAll(t, resp.Body); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s %s: %d %s, want 400", tc.path, tc.body, resp.StatusCode, got)
		}
	}
	if up.calls.Load() != 0 || native.calls.Load() != 0 {
		t.Errorf("upstream calls = %d, native = %d, want 0", up.calls.Load(), native.calls.Load())
	}
}

func TestPlaygroundCaps(t *testing.T) {
	e, up, g := playgroundEnv(t, usage3in1out)
	req := e.playgroundRequest(e.keyID, "", "mock/gpt-test")
	n := 129
	req.Chat.N = &n
	w, _ := runPlay(t, e, g, req)
	if w.Code != http.StatusBadRequest || up.calls.Load() != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestUnpricedModelUnderBudget(t *testing.T) {
	for _, scope := range []store.ScopeType{store.ScopeKey, store.ScopeTeam, store.ScopeOrg} {
		t.Run(string(scope), func(t *testing.T) {
			e, up := newChatEnv(t, okChat, envOpts{pricing: testCatalog(t)})
			id := map[store.ScopeType]string{store.ScopeKey: e.keyID, store.ScopeTeam: e.teamID, store.ScopeOrg: e.orgID}[scope]
			e.setBudget(scope, id, store.PeriodMonthly, 1<<40, 0)
			do403(t, e, e.server(), http.MethodPost, "/v1/chat/completions", chatBody("local/llama", ""), "model_unpriced")
			do403(t, e, e.server(), http.MethodPost, "/v1/embeddings", embBody("local/llama", `"hi"`, ""), "model_unpriced")
			if up.calls.Load() != 0 {
				t.Errorf("upstream calls = %d, want 0", up.calls.Load())
			}
		})
	}
	t.Run("unpriced fallback", func(t *testing.T) {
		e := routeEnv(t, envOpts{}, fb2+`}`) // no catalogue: only overrides price
		up1 := e.addUpstream("up1", okChat, `{"input_per_mtok":1,"output_per_mtok":1}`)
		up2 := e.addUpstream("up2", okChat)
		e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
		do403(t, e, e.server(), http.MethodPost, "/v1/chat/completions", chatBody("team-default", ""), "model_unpriced")
		if up1.calls.Load() != 0 || up2.calls.Load() != 0 {
			t.Errorf("calls = %d, %d, want 0", up1.calls.Load(), up2.calls.Load())
		}
	})
	t.Run("no budget and price 0 work", func(t *testing.T) {
		e := routeEnv(t, envOpts{}, fb2+`}`)
		e.addUpstream("up1", okChat, `{"input_per_mtok":0,"output_per_mtok":0}`)
		e.addUpstream("up2", okChat, `{"input_per_mtok":0,"output_per_mtok":0}`)
		srv := e.server()
		resp := e.do(srv, chatBody("local/llama", ""))
		if body := readAll(t, resp.Body); resp.StatusCode == http.StatusForbidden {
			t.Errorf("no budget: %d %s", resp.StatusCode, body)
		}
		e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
		resp = e.do(srv, chatBody("team-default", ""))
		if body := readAll(t, resp.Body); resp.StatusCode != http.StatusOK {
			t.Errorf("price 0: %d %s", resp.StatusCode, body)
		}
	})
}

func TestFailingCallsKeepTheRPMCharge(t *testing.T) {
	tests := []struct{ name, path, body string }{
		{"chat", "/v1/chat/completions", chatBody("mock/gpt-test", "")},
		{"stream", "/v1/chat/completions", chatBody("mock/gpt-test", `"stream":true`)},
		{"embeddings", "/v1/embeddings", embBody("mock/gpt-test", `"hi"`, "")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, up := newChatEnv(t, failWith(http.StatusInternalServerError), envOpts{now: frozenClock()})
			e.keyPolicy(`{"rate_limits":{"rpm":1}}`)
			srv := e.server()
			for i := range 50 {
				resp := e.doPath(srv, http.MethodPost, tc.path, tc.body)
				body := readAll(t, resp.Body)
				if first := i == 0; first != (resp.StatusCode != http.StatusTooManyRequests) {
					t.Fatalf("request %d: %d %s", i, resp.StatusCode, body)
				}
			}
			if up.calls.Load() != 1 {
				t.Errorf("upstream calls = %d, want 1", up.calls.Load())
			}
		})
	}
}

// resolveKey is the effective policy of the valid key.
func resolveKey(e *env) (*policy.Effective, error) {
	s := e.hold.Current()
	k, ok := s.KeyByID(e.keyID)
	if !ok {
		e.t.Fatal("key not in snapshot")
	}
	return policy.NewEngine().Resolve(s, k)
}
