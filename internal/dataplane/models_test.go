package dataplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
)

// Org A slugs a key sees with no policy (see newEnv): the disabled model, the
// disabled provider and org B's model are never listed.
var baseSlugs = []string{"huggingface/meta-llama/Llama-3.1-8B", "local/llama", "mock/gpt-test"}

const (
	fallbackCfg = `{"strategy":{"mode":"fallback"},"targets":[{"model":"mock/gpt-test"},{"model":"local/llama"}]}`
	teamAlias   = "team-default"
)

type listedModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created *int64 `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// listModels GETs /v1/models with the org A key and returns the parsed entries.
func listModels(t *testing.T, e *env) []listedModel {
	t.Helper()
	return listModelsWith(t, e, e.token)
}

func listModelsWith(t *testing.T, e *env, token string) []listedModel {
	t.Helper()
	resp := e.doPathCtx(t.Context(), e.server(), token, http.MethodGet, "/v1/models", "")
	body := readAll(t, resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models = %d %s", resp.StatusCode, body)
	}
	var out struct {
		Object string        `json:"object"`
		Data   []listedModel `json:"data"`
	}
	must(t, json.Unmarshal([]byte(body), &out))
	if out.Object != "list" {
		t.Fatalf("object = %q, want list", out.Object)
	}
	return out.Data
}

func ids(ms []listedModel) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func wantIDs(t *testing.T, got []listedModel, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	slices.Sort(want)
	if g := ids(got); !slices.Equal(g, want) {
		t.Errorf("listed = %v, want %v", g, want)
	}
}

// orgKey creates an enabled virtual key in org and returns its plaintext.
func (e *env) orgKey(org string) string {
	e.t.Helper()
	gk, err := secrets.GenerateKey()
	must(e.t, err)
	k, err := e.st.CreateVirtualKey(e.t.Context(), store.VirtualKey{OrgID: org, Name: "k", KeyHash: gk.Hash, KeyPrefix: gk.Prefix})
	must(e.t, err)
	e.setPolicy(store.ScopeKey, k.ID, completeLimits)
	return gk.Plaintext.Reveal()
}

// addAlias stores a config and an alias for it in org A.
func (e *env) addAlias(name, body string) {
	e.t.Helper()
	e.setAlias(name, e.setConfig("cfg-"+name, body))
}

func TestModelsListShape(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addAlias(teamAlias, fallbackCfg)

	resp := e.doPath(e.server(), http.MethodGet, "/v1/models", "")
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("status = %d ct = %q body = %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	var out struct {
		Object string        `json:"object"`
		Data   []listedModel `json:"data"`
	}
	must(t, json.Unmarshal([]byte(body), &out))
	wantIDs(t, out.Data, append(slices.Clone(baseSlugs), teamAlias)...)
	if !slices.IsSorted(ids(out.Data)) {
		t.Errorf("not sorted by id: %v", ids(out.Data))
	}
	for _, m := range out.Data {
		if m.Object != "model" || m.Created == nil || *m.Created <= 0 {
			t.Errorf("entry %+v: want object=model and a positive created", m)
		}
		wantOwner := strings.SplitN(m.ID, "/", 2)[0]
		if m.ID == teamAlias {
			wantOwner = "gateway"
		}
		if m.OwnedBy != wantOwner {
			t.Errorf("%s owned_by = %q, want %q", m.ID, m.OwnedBy, wantOwner)
		}
	}
}

func TestModelsEmptyOrgReturnsEmptyArray(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	org, err := e.st.CreateOrg(t.Context(), store.Org{Slug: "empty", Name: "Empty"})
	must(t, err)
	tok := e.orgKey(org.ID)
	resp := e.doPathCtx(t.Context(), e.server(), tok, http.MethodGet, "/v1/models", "")
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(body, `"data":[]`) {
		t.Fatalf("status = %d body = %s, want data as an empty array", resp.StatusCode, body)
	}
}

func TestModelsOrgScoped(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addAlias(teamAlias, fallbackCfg)
	// Org B has its own model and an alias with the same name as org A's.
	cfg, err := e.st.CreateConfig(t.Context(), store.Config{OrgID: e.otherOrgID, Name: "b", Body: json.RawMessage(`{"model":"other/theirs"}`)})
	must(t, err)
	_, err = e.st.CreateAlias(t.Context(), store.Alias{OrgID: e.otherOrgID, Name: "b-only", ConfigID: cfg.ID})
	must(t, err)
	bTok := e.orgKey(e.otherOrgID)

	wantIDs(t, listModels(t, e), append(slices.Clone(baseSlugs), teamAlias)...)
	wantIDs(t, listModelsWith(t, e, bTok), "b-only", "other/theirs")
}

func TestModelsDisabledModelAndProviderOmitted(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	got := ids(listModels(t, e))
	for _, bad := range []string{"mock/disabled-model", "off/any"} {
		if slices.Contains(got, bad) {
			t.Errorf("%s is listed although it is disabled", bad)
		}
	}
}

func TestModelsNestedSlugListed(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	if !slices.Contains(ids(listModels(t, e)), "huggingface/meta-llama/Llama-3.1-8B") {
		t.Error("nested slug is not listed with its full path")
	}
}

func TestModelsListHonoursAllow(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		want   []string
	}{
		{"no policy lists everything", ``, append(slices.Clone(baseSlugs), teamAlias)},
		{"glob", `{"allow":["mock/*"]}`, []string{"mock/gpt-test"}},
		{"alias name only, targets not listed", `{"allow":["team-default"]}`, []string{teamAlias}},
		{"empty allow lists nothing", `{"allow":[]}`, nil},
		{"star allows all", `{"allow":["*"]}`, append(slices.Clone(baseSlugs), teamAlias)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			e.addAlias(teamAlias, fallbackCfg)
			if tt.policy != "" {
				e.setPolicy(store.ScopeKey, e.keyID, tt.policy)
			}
			wantIDs(t, listModels(t, e), tt.want...)
		})
	}
}

func TestModelsListHonoursDeny(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		want   []string
	}{
		{"glob", `{"deny":["huggingface/*"]}`, []string{"local/llama", "mock/gpt-test", teamAlias}},
		{"deny beats allow", `{"allow":["*"],"deny":["mock/gpt-test"]}`, []string{"huggingface/meta-llama/Llama-3.1-8B", "local/llama", teamAlias}},
		{"alias named in deny", `{"deny":["team-default"]}`, baseSlugs},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			e.addAlias(teamAlias, fallbackCfg)
			e.setPolicy(store.ScopeKey, e.keyID, tt.policy)
			wantIDs(t, listModels(t, e), tt.want...)
		})
	}
}

func TestModelsAliasHiddenWhenAllTargetsDenied(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addAlias(teamAlias, fallbackCfg)
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["team-default"],"deny":["mock/*","local/*"]}`)
	wantIDs(t, listModels(t, e))
}

func TestModelsAliasListedWhenOneTargetLive(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addAlias(teamAlias, fallbackCfg)
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["team-default"],"deny":["mock/*"]}`)
	wantIDs(t, listModels(t, e), teamAlias)
}

func TestModelsAliasBranchesCountAsTargets(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	// local/llama is only reachable through the condition branch.
	e.addAlias(teamAlias, `{"model":"mock/gpt-test","conditions":[{"if":{"stream":true},"then":{"model":"local/llama"}}]}`)
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["team-default"],"deny":["mock/*"]}`)
	wantIDs(t, listModels(t, e), teamAlias)
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["team-default"],"deny":["mock/*","local/*"]}`)
	wantIDs(t, listModels(t, e))
}

func TestModelsAliasHiddenWhenNoTargetResolves(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addAlias(teamAlias, `{"strategy":{"mode":"fallback"},"targets":[{"model":"ghost/none"},{"model":"mock/disabled-model"},{"model":"off/any"}]}`)
	wantIDs(t, listModels(t, e), baseSlugs...)
}

func TestModelsAliasWithInvalidConfigOmittedAndLoggedOnce(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	cfgID := e.setConfig("bad", `{"model":"SENTINELCFG"}`)
	e.setAlias("broken", cfgID)
	for range 3 {
		wantIDs(t, listModels(t, e), baseSlugs...)
	}
	logs := e.logs.String()
	if n := strings.Count(logs, cfgID); n != 1 {
		t.Errorf("config id logged %d times, want once:\n%s", n, logs)
	}
	if strings.Contains(logs, "SENTINELCFG") {
		t.Errorf("logs echo the config body:\n%s", logs)
	}
}

func TestModelsKeyCannotWidenOrgAllow(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"allow":["local/*"]}`)
	wantIDs(t, listModels(t, e), "local/llama")
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/*","local/*"]}`)
	wantIDs(t, listModels(t, e), "local/llama")
}

func TestModelsOrgDenyCannotBeLiftedByKey(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeOrg, e.orgID, `{"deny":["mock/gpt-test"]}`)
	e.setPolicy(store.ScopeKey, e.keyID, `{"allow":["mock/gpt-test"]}`)
	wantIDs(t, listModels(t, e))
}

// TestModelsMatchChatDecisions ties the listing to enforcement: every listed
// name passes chat's policy check, and every unlisted name is a 403 there.
func TestModelsMatchChatDecisions(t *testing.T) {
	policies := []string{
		``,
		`{"allow":["mock/*"]}`,
		`{"allow":["team-default"]}`,
		`{"allow":[]}`,
		`{"deny":["huggingface/*"]}`,
		`{"allow":["*"],"deny":["mock/gpt-test"]}`,
		`{"deny":["team-default"]}`,
		`{"allow":["team-default"],"deny":["mock/*","local/*"]}`,
		`{"allow":["team-default"],"deny":["mock/*"]}`,
	}
	universe := append(slices.Clone(baseSlugs), teamAlias)
	for _, pol := range policies {
		t.Run(pol, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			e.addAlias(teamAlias, fallbackCfg)
			if pol != "" {
				e.setPolicy(store.ScopeKey, e.keyID, pol)
			}
			listed := ids(listModels(t, e))
			for _, name := range universe {
				status, code, body := polReq(t, e, name)
				if slices.Contains(listed, name) {
					if status == http.StatusForbidden {
						t.Errorf("%s is listed but chat says 403 %s", name, code)
					}
					continue
				}
				if status != http.StatusForbidden {
					t.Errorf("%s is not listed but chat gave %d %s", name, status, body)
				}
			}
		})
	}
}

func TestModelsRequiresAuth(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	var first string
	for _, tok := range []string{"", "gw-unknown", e.disabledToken, e.expiredToken} {
		resp := e.doPathCtx(t.Context(), srv, tok, http.MethodGet, "/v1/models", "")
		body := readAll(t, resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: status = %d body = %s, want 401", tok, resp.StatusCode, body)
		}
		if first == "" {
			first = body
		} else if body != first {
			t.Errorf("token %q: body differs from the first 401: %s vs %s", tok, body, first)
		}
	}
}

func TestModelsInvalidPolicyFailsClosed500(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeTeam, e.teamID, `{"deny":"SENTINEL-POLICY-BODY"}`)
	resp := e.doPath(e.server(), http.MethodGet, "/v1/models", "")
	body := readAll(t, resp.Body)
	if resp.StatusCode != http.StatusInternalServerError || errCode(t, body) != "policy_invalid" {
		t.Fatalf("status = %d body = %s, want 500 policy_invalid", resp.StatusCode, body)
	}
	if strings.Contains(body, "SENTINEL-POLICY-BODY") || strings.Contains(e.logs.String(), "SENTINEL-POLICY-BODY") {
		t.Error("the policy body leaked")
	}
}

func TestModelsChangeAppliesAfterRebuild(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	wantIDs(t, listModels(t, e), baseSlugs...)
	e.setPolicy(store.ScopeKey, e.keyID, `{"deny":["mock/*"]}`)
	wantIDs(t, listModels(t, e), "huggingface/meta-llama/Llama-3.1-8B", "local/llama")
	e.addModel("mock", "extra", "up-extra")
	e.setPolicy(store.ScopeKey, e.keyID, `{}`)
	wantIDs(t, listModels(t, e), append(slices.Clone(baseSlugs), "mock/extra")...)
}

func TestModelsDoesNotEmitUsageEvent(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	_ = listModels(t, e)
	resp := e.do(srv, chatBody("mock/gpt-test", ""))
	_ = readAll(t, resp.Body)
	if ev := e.events.next(t); ev.Surface != canonical.SurfaceChatCompletions {
		t.Errorf("first event is surface %q: the listing emitted one", ev.Surface)
	}
}

func TestModelsDoesNotConsumeRPM(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.keyPolicy(`{"rate_limits":{"rpm":1}}`)
	for range 5 {
		_ = listModels(t, e)
	}
	resp := e.do(e.server(), chatBody("mock/gpt-test", ""))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("the one chat request after 5 listings: %d %s", resp.StatusCode, body)
	}
}

func TestModelsMethods(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	head := e.doPath(srv, http.MethodHead, "/v1/models", "")
	if body := readAll(t, head.Body); head.StatusCode != 200 || body != "" {
		t.Errorf("HEAD = %d with body %q, want 200 and none", head.StatusCode, body)
	}
	if head.Header.Get("Content-Length") == "" || head.Header.Get("Content-Length") == "0" {
		t.Errorf("HEAD Content-Length = %q", head.Header.Get("Content-Length"))
	}
	post := e.doPath(srv, http.MethodPost, "/v1/models", `{}`)
	_ = readAll(t, post.Body)
	if post.StatusCode != http.StatusMethodNotAllowed || post.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("POST = %d Allow = %q, want 405 \"GET, HEAD\"", post.StatusCode, post.Header.Get("Allow"))
	}
}

func TestModelsHotPathNoStoreAccess(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.addAlias(teamAlias, fallbackCfg)
	mgr := snapshot.NewManager(e.st, e.dec, snapshot.Options{})
	must(t, mgr.Start(t.Context()))
	t.Cleanup(mgr.Stop)
	e.handler = NewHandler(Deps{Snapshots: mgr.Holder(), Providers: e.reg, Usage: e.events})
	srv := e.server()

	must(t, e.st.Close())

	resp := e.doPathCtx(t.Context(), srv, e.token, http.MethodGet, "/v1/models", "")
	body := readAll(t, resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(body, teamAlias) || !strings.Contains(body, "mock/gpt-test") {
		t.Fatalf("listing after store close: %d %s", resp.StatusCode, body)
	}
}

func TestModelsLogsHaveNoSecrets(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	srv := e.server()
	_ = listModels(t, e)
	bad := e.doPathCtx(t.Context(), srv, "gw-not-a-key", http.MethodGet, "/v1/models", "")
	_ = readAll(t, bad.Body)
	logs := e.logs.String()
	for _, s := range []string{e.token, "gw-not-a-key", providerSecret} {
		if strings.Contains(logs, s) {
			t.Errorf("logs contain %q:\n%s", s, logs)
		}
	}
}

// BenchmarkModelsList lists 500 models and 50 aliases through the handler. It is
// informational (see WI-22 Risk 5): the result decides whether to cache the list.
func BenchmarkModelsList(b *testing.B) {
	e := newEnv(b, http.HandlerFunc(okChat), envOpts{})
	ctx := b.Context()
	for p := range 10 {
		prov, err := e.st.CreateProvider(ctx, store.Provider{OrgID: e.orgID, Slug: "bp" + strconv.Itoa(p), Type: "openai-compatible", Name: "bp", BaseURL: e.upstream.URL + "/v1", Enabled: true})
		must(b, err)
		for m := range 50 {
			_, err := e.st.CreateModel(ctx, store.Model{ProviderID: prov.ID, Name: "m" + strconv.Itoa(m), UpstreamID: "up", Enabled: true})
			must(b, err)
		}
	}
	for a := range 50 {
		cfg, err := e.st.CreateConfig(ctx, store.Config{OrgID: e.orgID, Name: "c" + strconv.Itoa(a), Body: json.RawMessage(`{"strategy":{"mode":"fallback"},"targets":[{"model":"bp0/m1"},{"model":"bp1/m2"}]}`)})
		must(b, err)
		_, err = e.st.CreateAlias(ctx, store.Alias{OrgID: e.orgID, Name: "alias-" + strconv.Itoa(a), ConfigID: cfg.ID})
		must(b, err)
	}
	e.keyPolicy(`{"allow":["*"],"deny":["bp9/*"]}`)
	h := e.handler
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+e.token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}
