package dataplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

type cacheEnv struct {
	*env
	t   *testing.T
	srv *httptest.Server
	up  *upstreamRecorder
}

// newCacheEnv routes alias "cached" to one upstream under the given cache
// object.
func newCacheEnv(t *testing.T, cacheJSON string) *cacheEnv {
	t.Helper()
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	up := e.addUpstream("c", okChat)
	e.setAlias("cached", e.setConfig("cached", `{"model":"c/m","cache":`+cacheJSON+`}`))
	return &cacheEnv{env: e, t: t, srv: e.server(), up: up}
}

// newKey adds a key with the given policy, on the test team or on none.
func (e *cacheEnv) newKey(onTeam bool, policy string) string {
	e.t.Helper()
	gk, err := secrets.GenerateKey()
	must(e.t, err)
	vk := store.VirtualKey{OrgID: e.orgID, Name: gk.Prefix, KeyHash: gk.Hash, KeyPrefix: gk.Prefix}
	if onTeam {
		vk.TeamID = &e.teamID
	}
	got, err := e.st.CreateVirtualKey(e.t.Context(), vk)
	must(e.t, err)
	_, err = e.st.UpsertPolicy(e.t.Context(), store.ScopeKey, got.ID, json.RawMessage(policy))
	must(e.t, err)
	e.rebuild()
	return gk.Plaintext.Reveal()
}

// send posts body to path with token and checks the status and cache header.
func (e *cacheEnv) send(token, path, body string, status int, want string, hdr ...string) telemetry.Event {
	e.t.Helper()
	r := e.doPathCtx(e.t.Context(), e.srv, token, http.MethodPost, path, body, hdr...)
	got := readAll(e.t, r.Body)
	if r.StatusCode != status || r.Header.Get(headerCache) != want {
		e.t.Fatalf("status %d cache %q, want %d %q: %s", r.StatusCode, r.Header.Get(headerCache), status, want, got)
	}
	return e.events.next(e.t)
}

func (e *cacheEnv) chat(token, want string, hdr ...string) telemetry.Event {
	e.t.Helper()
	return e.send(token, "/v1/chat/completions", chatBody("cached", ""), http.StatusOK, want, hdr...)
}

func (e *cacheEnv) calls(n int32) {
	e.t.Helper()
	if got := e.up.calls.Load(); got != n {
		e.t.Fatalf("upstream calls %d, want %d", got, n)
	}
}

// The "done when" of WI-36.
func TestCacheCrossKeyReadFails(t *testing.T) {
	e := newCacheEnv(t, `{"mode":"simple"}`)
	other := e.newKey(true, completeLimits) // same team, same config, same request
	e.chat(e.token, "miss")
	hit := e.chat(e.token, "hit")
	if hit.CostNanoUSD != 0 || hit.Tags[TagCache] != "hit" || hit.Usage.TotalTokens != 18 || hit.Attempts != 0 || hit.ProviderSlug != "c" {
		t.Fatalf("hit event %+v", hit)
	}
	e.calls(1)
	e.chat(other, "miss")
	e.calls(2)
}

func TestCacheWidenedScope(t *testing.T) {
	for _, tc := range []struct{ scope, teammate, outsider string }{
		{"team", "hit", "miss"},
		{"org", "hit", "hit"},
	} {
		t.Run(tc.scope, func(t *testing.T) {
			e := newCacheEnv(t, `{"mode":"simple","scope":"`+tc.scope+`"}`)
			mate, outsider := e.newKey(true, completeLimits), e.newKey(false, completeLimits)
			e.chat(e.token, "miss")
			e.chat(mate, tc.teammate)
			e.chat(outsider, tc.outsider)
		})
	}
}

// A shared entry still answers to the reader's own policy and limits.
func TestCacheHitObeysPolicy(t *testing.T) {
	e := newCacheEnv(t, `{"mode":"simple","scope":"org"}`)
	body := chatBody("cached", "")
	notAllowed := e.newKey(true, `{"allow":["other"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`)
	denied := e.newKey(true, `{"allow":["*"],"deny":["c/m"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true}`)
	limited := e.newKey(true, `{"allow":["*"],"rate_limits":{"rpm":1,"tpm":0},"unlimited_budget":true}`)
	e.chat(e.token, "miss")
	e.send(notAllowed, "/v1/chat/completions", body, http.StatusForbidden, "")
	e.send(denied, "/v1/chat/completions", body, http.StatusForbidden, "")
	e.chat(limited, "hit")
	e.send(limited, "/v1/chat/completions", body, http.StatusTooManyRequests, "")
	e.calls(1)
}

func TestCacheBypass(t *testing.T) {
	e := newCacheEnv(t, `{"mode":"simple","scope":"org"}`)
	zero := e.newKey(true, `{"allow":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true,"zero_retention":true}`)
	e.chat(e.token, "", headerCache, "no-store") // no write
	e.chat(zero, "")                             // no write
	e.chat(e.token, "miss")
	e.chat(e.token, "", headerCache, "no-store") // no read
	e.chat(zero, "")                             // no read
	e.calls(5)
	e.chat(e.token, "hit")

	// Another request, a slug without a config and a stream are not served.
	e.send(e.token, "/v1/chat/completions", chatBody("cached", `"temperature":0.5`), http.StatusOK, "miss")
	e.send(e.token, "/v1/chat/completions", chatBody("c/m", ""), http.StatusOK, "")
	e.send(e.token, "/v1/chat/completions", chatBody("c/m", ""), http.StatusOK, "")
	e.calls(8)
	r := e.do(e.srv, chatBody("cached", `"stream":true`))
	readAll(t, r.Body)
	if r.Header.Get(headerCache) != "" {
		t.Fatal("a stream must not use the cache")
	}
}

func TestCacheOffByDefault(t *testing.T) {
	e := newCacheEnv(t, `{"ttl_s":60}`)
	e.chat(e.token, "")
	e.chat(e.token, "")
	e.calls(2)
}

func TestCacheMessages(t *testing.T) {
	e := newCacheEnv(t, `{"mode":"simple"}`)
	msg := func(content string) string {
		return `{"model":"cached","max_tokens":64,"messages":[{"role":"user","content":` + content + `}]}`
	}
	image := func(data string) string {
		return msg(`[{"type":"text","text":"what is this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]`)
	}
	e.send(e.token, "/v1/messages", image("AAAA"), http.StatusOK, "miss")
	e.send(e.token, "/v1/messages", image("AAAA"), http.StatusOK, "hit")
	// Same text, another image: the text view would collide, the key must not.
	e.send(e.token, "/v1/messages", image("BBBB"), http.StatusOK, "miss")
	// A chat reply is never served to a Messages caller, or the reverse.
	e.chat(e.token, "miss")
	e.send(e.token, "/v1/messages", msg(`"`+sentinelPrompt+`"`), http.StatusOK, "miss")
	e.calls(4)
}
