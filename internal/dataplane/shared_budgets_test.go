package dataplane

import (
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

// price is 1 USD per million tokens, so one okChat reply (11 in, 7 out) costs
// 18000 nano-USD.
const (
	price    = `{"input_per_mtok":1,"output_per_mtok":1}`
	reply18k = 18_000
)

// sharedBudget creates a monthly shared budget, limited to providerSlug when
// set, and attaches it to the test key.
func sharedBudget(e *env, providerSlug string, limit int64) string {
	e.t.Helper()
	ctx := e.t.Context()
	b := store.SharedBudget{OrgID: e.orgID, Name: "b-" + providerSlug}
	if providerSlug != "" {
		_, p := provFor(e.t, e, providerSlug)
		b.ProviderID = &p.ID
	}
	b, err := e.st.CreateSharedBudget(ctx, b)
	must(e.t, err)
	must(e.t, e.st.SetKeySharedBudgets(ctx, e.keyID, []string{b.ID}))
	e.setBudget(store.ScopeShared, b.ID, store.PeriodMonthly, limit, 0)
	return b.ID
}

func TestProviderBudgetMovesTrafficThenRejects(t *testing.T) {
	for name, body := range map[string]string{
		"roundrobin":  `{"strategy":{"mode":"roundrobin"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`,
		"loadbalance": `{"strategy":{"mode":"loadbalance"},"targets":[{"model":"a/m","weight":100},{"model":"b/m","weight":1e-9}]}`,
		"fallback":    `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			a, b := e.addUpstream("a", okChat, price), e.addUpstream("b", okChat, price)
			e.setAlias("gpt-5.6", e.setConfig("m", body))
			budget := sharedBudget(e, "a", reply18k+1)
			srv := e.server()
			for i := range 8 {
				resp := e.do(srv, chatBody("gpt-5.6", ""))
				if out := readAll(t, resp.Body); resp.StatusCode != 200 {
					t.Fatalf("request %d: status %d %s", i, resp.StatusCode, out)
				}
			}
			// a serves until its budget is gone (two replies), b takes the rest.
			if a.calls.Load() != 2 || b.calls.Load() != 6 {
				t.Errorf("calls a=%d b=%d, want 2 and 6", a.calls.Load(), b.calls.Load())
			}
			// Only a's calls count.
			if st := e.budget(store.ScopeShared, budget, store.PeriodMonthly); st.Spent != 2*reply18k || st.Reserved != 0 {
				t.Errorf("state = %+v, want spent %d", st, 2*reply18k)
			}

			// With a as the only deployment there is nowhere left to go.
			e.setAlias("only-a", e.setConfig("only-a", `{"model":"a/m"}`))
			for _, model := range []string{"only-a", "a/m"} {
				resp := e.do(srv, chatBody(model, ""))
				out := readAll(t, resp.Body)
				if resp.StatusCode != 429 || resp.Header.Get("x-gw-budget-exhausted") != "shared" || !strings.Contains(out, "insufficient_quota") {
					t.Errorf("%s: status %d %s", model, resp.StatusCode, out)
				}
			}
			if a.calls.Load() != 2 {
				t.Errorf("a was called with a spent budget")
			}
		})
	}
}

// A turned-off deployment is not somewhere to move traffic to.
func TestProviderBudgetIgnoresTurnedOffDeployments(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addUpstream("a", okChat, price)
	e.addUpstream("b", okChat, price)
	deploymentName(e, `{"model":"a/m"},{"model":"b/m","weight":0}`)
	sharedBudget(e, "a", 0)
	resp := e.do(e.server(), chatBody("gpt-5.6", ""))
	if out := readAll(t, resp.Body); resp.StatusCode != 429 {
		t.Errorf("status %d %s, want 429", resp.StatusCode, out)
	}
}

// In strict mode a provider budget with room only for a clamped reply loses to
// a deployment that can give the whole reply.
func TestProviderBudgetStrictPrefersWholeReply(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	a, b := e.addUpstream("a", okChat, price), e.addUpstream("b", okChat, price)
	e.setAlias("gpt-5.6", e.setConfig("m", `{"strategy":{"mode":"fallback"},"targets":[{"model":"a/m"},{"model":"b/m"}]}`))
	e.setPolicy(store.ScopeKey, e.keyID, `{"budget_enforcement":"strict"}`)
	sharedBudget(e, "a", 1_000_000) // about 1000 tokens of the 4096 reserved
	resp := e.do(e.server(), chatBody("gpt-5.6", ""))
	out := readAll(t, resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("x-gw-warning") != "" || a.calls.Load() != 0 || b.calls.Load() != 1 {
		t.Errorf("status %d %s warning %q calls a=%d b=%d", resp.StatusCode, out, resp.Header.Get("x-gw-warning"), a.calls.Load(), b.calls.Load())
	}
}

// A shared budget satisfies the key's budget requirement only when it counts
// every provider.
func TestSharedBudgetAndKeyCompleteness(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addUpstream("a", okChat, price)
	e.setRawPolicy(store.ScopeKey, e.keyID, `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0}}`)
	srv := e.server()
	get := func() (int, string) {
		resp := e.do(srv, chatBody("a/m", ""))
		return resp.StatusCode, readAll(t, resp.Body)
	}
	sharedBudget(e, "a", 1_000_000)
	if code, out := get(); code != 403 || !strings.Contains(out, "key_limits_missing") {
		t.Errorf("provider budget only: status %d %s", code, out)
	}
	sharedBudget(e, "", 1_000_000)
	if code, out := get(); code != 200 {
		t.Errorf("shared budget: status %d %s", code, out)
	}
}
