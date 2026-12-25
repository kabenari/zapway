package dataplane

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// playgroundEnv is a priced env with its Gateway, whose HTTP handler serves
// env.server so both paths share one pipeline.
func playgroundEnv(t *testing.T, h http.HandlerFunc) (*env, *upstreamRecorder, *Gateway) {
	t.Helper()
	e, up := newChatEnv(t, h, envOpts{pricing: testCatalog(t), now: frozenClock()})
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Pricing: testCatalog(t), Admitter: e.adm, Now: frozenClock()})
	e.handler = g.Handler()
	return e, up, g
}

func (e *env) playgroundRequest(keyID, cfgID, model string) PlaygroundRequest {
	return PlaygroundRequest{
		OrgID: e.orgID, UserID: e.userID, KeyID: keyID, ConfigID: cfgID, TraceID: "trace-pg",
		Chat: &canonical.ChatRequest{Model: model, Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(sentinelPrompt)}}},
	}
}

func runPlay(t *testing.T, e *env, g *Gateway, r PlaygroundRequest) (*httptest.ResponseRecorder, telemetry.Event) {
	t.Helper()
	w := httptest.NewRecorder()
	ev, err := g.RunPlayground(t.Context(), w, r)
	must(t, err)
	e.events.next(t)
	return w, ev
}

func TestPlaygroundAsKey(t *testing.T) {
	e, up, g := playgroundEnv(t, usage3in1out)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)

	req := e.playgroundRequest(e.keyID, "", "mock/gpt-test")
	req.Metadata = map[string]string{"env": "dev"}
	w, ev := runPlay(t, e, g, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatalf("= %d %s", w.Code, w.Body)
	}
	if ev.KeyID != e.keyID || ev.UserID != e.userID || ev.TeamID != e.teamID || ev.OrgID != e.orgID {
		t.Errorf("identity = %+v", ev)
	}
	if ev.Tags[TagSource] != SourcePlayground || ev.Tags["env"] != "dev" || len(req.Metadata) != 1 {
		t.Errorf("tags = %v, metadata = %v", ev.Tags, req.Metadata)
	}
	if !ev.Stream || ev.Outcome != telemetry.OutcomeOK || !ev.Priced || ev.CostNanoUSD != costFor3In1Out || ev.TraceID != "trace-pg" {
		t.Errorf("event = %+v", ev)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Spent != costFor3In1Out || got.Reserved != 0 {
		t.Errorf("budget = %+v", got)
	}
	if up.calls.Load() != 1 || strings.Contains(e.logs.String(), sentinelPrompt) {
		t.Errorf("calls = %d, or prompt logged", up.calls.Load())
	}
}

func TestPlaygroundAsConfig(t *testing.T) {
	e, up, g := playgroundEnv(t, usage3in1out)
	// Conditions must not see the source tag.
	cfg := e.setConfig("cfg", `{"model":"mock/gpt-test","conditions":[`+
		`{"if":{"metadata.gw.source":"playground"},"then":{"model":"local/llama"}}]}`)
	// The key's own budget and policy are not the config run's.
	e.keyPolicy(`{"deny_models":["mock/gpt-test"]}`)
	e.setBudget(store.ScopeOrg, e.orgID, store.PeriodMonthly, 1<<40, 0)

	w, ev := runPlay(t, e, g, e.playgroundRequest("", cfg, "anything"))
	if w.Code != 200 {
		t.Fatalf("= %d %s", w.Code, w.Body)
	}
	if ev.KeyID != "" || ev.TeamID != "" || ev.UserID != e.userID || ev.ProviderSlug != "mock" || ev.Tags[TagSource] != SourcePlayground {
		t.Errorf("event = %+v", ev)
	}
	if got := e.budget(store.ScopeOrg, e.orgID, store.PeriodMonthly); got.Spent != costFor3In1Out {
		t.Errorf("org budget = %+v", got)
	}
	if up.calls.Load() != 1 {
		t.Errorf("calls = %d", up.calls.Load())
	}

	e.setPolicy(store.ScopeOrg, e.orgID, `{"required_metadata":["team"]}`)
	w, ev = runPlay(t, e, g, e.playgroundRequest("", cfg, "anything"))
	if w.Code != 400 || errCode(t, w.Body.String()) != "missing_metadata" || ev.Tags[TagSource] != SourcePlayground {
		t.Errorf("= %d %s", w.Code, w.Body)
	}
}

func TestPlaygroundIdentityErrors(t *testing.T) {
	e, up := newChatEnv(t, usage3in1out, envOpts{})
	// The real clock: the expired key expired an hour before now.
	g := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events})
	cfg := e.setConfig("cfg", `{"targets":[{"model":"mock/gpt-test"}]}`)
	ids := map[string]string{}
	keys, err := e.st.ListVirtualKeys(t.Context(), e.orgID)
	must(t, err)
	for _, k := range keys {
		ids[k.Name] = k.ID
	}
	foreign := e.playgroundRequest("", cfg, "mock/gpt-test")
	foreign.OrgID = e.otherOrgID
	foreignKey := e.playgroundRequest(e.keyID, "", "mock/gpt-test")
	foreignKey.OrgID = e.otherOrgID
	for name, tc := range map[string]struct {
		req  PlaygroundRequest
		want error
	}{
		"neither":        {e.playgroundRequest("", "", "mock/gpt-test"), ErrPlaygroundIdentity},
		"both":           {e.playgroundRequest(e.keyID, cfg, "mock/gpt-test"), ErrPlaygroundIdentity},
		"unknown key":    {e.playgroundRequest("key_nope", "", "m"), ErrKeyNotFound},
		"foreign key":    {foreignKey, ErrKeyNotFound},
		"unknown config": {e.playgroundRequest("", "cfg_nope", "m"), ErrConfigNotFound},
		"foreign config": {foreign, ErrConfigNotFound},
		"disabled":       {e.playgroundRequest(ids["disabled"], "", "m"), ErrKeyInactive},
		"expired":        {e.playgroundRequest(ids["expired"], "", "m"), ErrKeyInactive},
	} {
		w := httptest.NewRecorder()
		if _, err := g.RunPlayground(t.Context(), w, tc.req); !errors.Is(err, tc.want) || w.Body.Len() != 0 {
			t.Errorf("%s: err = %v, body %q", name, err, w.Body)
		}
	}
	if up.calls.Load() != 0 || len(e.events.ch) != 0 {
		t.Errorf("calls = %d, events = %d", up.calls.Load(), len(e.events.ch))
	}
}

// A playground run takes from the same RPM bucket and budget as a real call.
func TestPlaygroundSharesKeyLimits(t *testing.T) {
	e, _, g := playgroundEnv(t, usage3in1out)
	e.keyPolicy(`{"rate_limits":{"rpm":1}}`)
	if w, _ := runPlay(t, e, g, e.playgroundRequest(e.keyID, "", "mock/gpt-test")); w.Code != 200 {
		t.Fatalf("playground = %d %s", w.Code, w.Body)
	}
	resp := e.do(e.server(), chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 429 {
		t.Fatalf("data plane = %d %s, want 429", resp.StatusCode, body)
	}
	e.events.next(t)

	e.keyPolicy(`{}`)
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodDaily, 1, 1)
	w, ev := runPlay(t, e, g, e.playgroundRequest(e.keyID, "", "mock/gpt-test"))
	if w.Code != 429 || ev.Outcome != telemetry.OutcomeError {
		t.Errorf("exhausted budget = %d %s", w.Code, w.Body)
	}
}

func TestPlaygroundConfigRunsDoNotGrowPolicyCache(t *testing.T) {
	e, _, g := playgroundEnv(t, usage3in1out)
	cfg := e.setConfig("cfg", `{"targets":[{"model":"mock/gpt-test"}]}`)
	e.setPolicy(store.ScopeOrg, e.orgID, `{"rate_limits":{"rpm":100000}}`)
	snap := e.hold.Current()
	key, _ := snap.KeyByID(e.keyID)
	if byHash, ok := snap.Key(secrets.HashKey(e.token)); !ok || byHash != key {
		t.Fatal("KeyByID and Key return different keys")
	}
	before, err := g.chat.policy.Resolve(snap, key)
	must(t, err)
	for range 20 {
		if w, _ := runPlay(t, e, g, e.playgroundRequest("", cfg, "mock/gpt-test")); w.Code != 200 {
			t.Fatalf("= %d %s", w.Code, w.Body)
		}
	}
	after, err := g.chat.policy.Resolve(snap, key)
	must(t, err)
	if before != after {
		t.Error("the key's cached policy was replaced")
	}
}

func TestPlaygroundCancelSettles(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e, _, g := playgroundEnv(t, func(w http.ResponseWriter, r *http.Request) {
		writeFrames(w, roleChunk, chunkJSON("partial"))
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1<<40, 0)
	ev, err := g.RunPlayground(ctx, httptest.NewRecorder(), e.playgroundRequest(e.keyID, "", "mock/gpt-test"))
	must(t, err)
	if ev.Outcome != telemetry.OutcomeClientClosed {
		t.Errorf("event = %+v", ev)
	}
	if got := e.budget(store.ScopeKey, e.keyID, store.PeriodMonthly); got.Reserved != 0 {
		t.Errorf("budget = %+v", got)
	}
}
