package admin_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
)

const upstreamSecret = "sk-test-not-real"

// wi24Upstream is a minimal OpenAI-compatible server. It accepts one bearer
// token and, like real providers, echoes a rejected one in its error message.
func wi24Upstream(t *testing.T, models bool) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); got != upstreamSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key: `+got+`","code":"invalid_api_key"}}`) //nolint:gosec // G705: a fake upstream that echoes the key, to prove the gateway does not
			return
		}
		switch {
		case models && r.URL.Path == "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"llama3.2"},{"id":"meta-llama/Llama-3.1-8B"}]}`)
		case r.URL.Path == "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"llama3.2","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (f *fx) mkUpstreamProvider(slug, url, secret string) string {
	f.t.Helper()
	id := f.must(f.do("POST", apiBase+"/providers", map[string]any{
		"slug": slug, "type": "openai-compatible", "base_url": url + "/v1",
		"settings": map[string]any{"auth_mode": "api_key"},
	}), 201)
	if secret != "" {
		f.must(f.do("POST", apiBase+"/providers/"+id+"/credentials", map[string]any{"secret": secret}), 201)
	}
	return id
}

type wi24Test struct {
	Status, Method, Message string
	Details                 map[string]string
}

func (f *fx) testProvider(id string, body map[string]any) wi24Test {
	f.t.Helper()
	r := f.do("POST", apiBase+"/providers/"+id+"/test", body)
	f.must(r, 200)
	var out wi24Test
	r.JSON(f.t, &out)
	return out
}

func TestConnectionAndImport(t *testing.T) {
	f := newFx(t)
	up := wi24Upstream(t, true)
	id := f.mkUpstreamProvider("good", up.URL, upstreamSecret)

	if got := f.testProvider(id, map[string]any{}); got.Status != "ok" || got.Method != "list_models" || got.Details["models"] != "2" {
		t.Fatalf("test = %+v", got)
	}

	r := f.do("GET", apiBase+"/providers/"+id+"/upstream-models", nil)
	f.must(r, 200)
	var found struct {
		Supported bool
		Data      []struct {
			ID       string
			Imported bool
		}
	}
	r.JSON(t, &found)
	if !found.Supported || len(found.Data) != 2 || found.Data[0].Imported {
		t.Fatalf("upstream models = %s", r.Body)
	}

	body := map[string]any{"models": []map[string]any{{"upstream_id": "llama3.2"}, {"upstream_id": "meta-llama/Llama-3.1-8B"}}}
	r = f.do("POST", apiBase+"/providers/"+id+"/models/import", body)
	f.must(r, 200)
	var imp struct {
		Created []struct{ ID, Slug string }
		Skipped []string
	}
	r.JSON(t, &imp)
	if len(imp.Created) != 2 || imp.Created[1].Slug != "good/meta-llama/Llama-3.1-8B" || len(imp.Skipped) != 0 {
		t.Fatalf("import = %s", r.Body)
	}
	r = f.do("POST", apiBase+"/providers/"+id+"/models/import", body)
	f.must(r, 200)
	r.JSON(t, &imp)
	if len(imp.Skipped) != 2 || len(imp.Created) != 0 {
		t.Fatalf("second import = %s", r.Body)
	}
}

func TestConnectionWithModel(t *testing.T) {
	f := newFx(t)
	up := wi24Upstream(t, false)
	id := f.mkUpstreamProvider("nolist", up.URL, upstreamSecret)

	if got := f.testProvider(id, map[string]any{}); got.Status != "unsupported" {
		t.Fatalf("no discovery: %+v", got)
	}
	r := f.do("GET", apiBase+"/providers/"+id+"/upstream-models", nil)
	f.must(r, 200)
	if !strings.Contains(string(r.Body), `"supported":false`) {
		t.Fatalf("upstream models = %s", r.Body)
	}
	mid := f.mkModel(id, "llama3.2")
	if got := f.testProvider(id, map[string]any{"model_id": mid}); got.Status != "ok" || got.Method != "chat" {
		t.Fatalf("chat test: %+v", got)
	}
	other := f.mkModel(f.mkProvider("another"), "m")
	r = f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{"model_id": other})
	if r.Code != 400 || r.errCode(t) != "invalid_reference" {
		t.Fatalf("foreign model = %d %s", r.Code, r.Body)
	}
}

func TestConnectionFailureHidesSecret(t *testing.T) {
	f := newFx(t)
	up := wi24Upstream(t, true)
	const bad = "sk-wrong-not-real"
	id := f.mkUpstreamProvider("bad", up.URL, bad)

	r := f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{})
	f.must(r, 200)
	var got wi24Test
	r.JSON(t, &got)
	if got.Status != "failed" || !strings.Contains(got.Message, "HTTP 401") {
		t.Fatalf("= %+v", got)
	}
	l := f.do("GET", apiBase+"/providers/"+id+"/upstream-models", nil)
	if l.Code != 502 || l.errCode(t) != "provider_request_failed" {
		t.Fatalf("discovery = %d %s", l.Code, l.Body)
	}
	for name, s := range map[string]string{"test": string(r.Body), "discovery": string(l.Body), "logs": f.logs.String()} {
		if strings.Contains(s, bad) {
			t.Errorf("%s leaks the credential: %s", name, s)
		}
	}
}

func TestConnectionNeedsMasterKey(t *testing.T) {
	f := newFx(t, withoutCipher())
	o := f.seedOtherOrg()
	r := f.do("POST", apiBase+"/providers/"+o.providerID+"/test", map[string]any{})
	if r.Code != 404 {
		t.Fatalf("other org = %d", r.Code)
	}
	id := f.mkProvider("p")
	if _, err := f.st.CreateCredential(t.Context(), store.ProviderCredential{ProviderID: id, Ciphertext: "x", KeyVersion: 1, Weight: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	r = f.do("POST", apiBase+"/providers/"+id+"/test", map[string]any{})
	if r.Code != 409 || r.errCode(t) != "master_key_not_configured" {
		t.Fatalf("= %d %s", r.Code, r.Body)
	}
}

func TestConfigsAndAliases(t *testing.T) {
	f := newFx(t)
	body := map[string]any{"strategy": map[string]any{"mode": "fallback"},
		"targets": []map[string]any{{"model": "a/one"}, {"model": "b/two"}}}
	cfg := f.must(f.do("POST", apiBase+"/configs", map[string]any{"name": "team", "body": body}), 201)

	r := f.do("POST", apiBase+"/configs", map[string]any{"name": "bad", "body": map[string]any{"targets": []any{}}})
	if r.Code != 400 || !strings.Contains(string(r.Body), "targets: empty") {
		t.Fatalf("bad body = %d %s", r.Code, r.Body)
	}
	r = f.do("PATCH", apiBase+"/configs/"+cfg, map[string]any{"body": map[string]any{"model": "a/one"}})
	f.must(r, 200)
	if !strings.Contains(string(r.Body), `"version":2`) {
		t.Fatalf("patch = %s", r.Body)
	}

	for _, name := range []string{"team/default", "Upper", ""} {
		r = f.do("POST", apiBase+"/aliases", map[string]any{"name": name, "config_id": cfg})
		if r.Code != 400 {
			t.Errorf("alias %q = %d", name, r.Code)
		}
	}
	r = f.do("POST", apiBase+"/aliases", map[string]any{"name": "x", "config_id": "cfg_nope"})
	if r.Code != 400 || r.errCode(t) != "invalid_reference" {
		t.Fatalf("dangling alias = %d %s", r.Code, r.Body)
	}
	al := f.must(f.do("POST", apiBase+"/aliases", map[string]any{"name": "team-default", "config_id": cfg}), 201)
	r = f.do("DELETE", apiBase+"/configs/"+cfg, nil)
	if r.Code != 409 || r.errCode(t) != "in_use" {
		t.Fatalf("delete in use = %d %s", r.Code, r.Body)
	}
	f.must(f.do("PATCH", apiBase+"/aliases/"+al, map[string]any{"name": "renamed"}), 200)
	f.must(f.do("DELETE", apiBase+"/aliases/"+al, nil), 204)
	f.must(f.do("DELETE", apiBase+"/configs/"+cfg, nil), 204)
}

func TestKeyPolicyAndBudgets(t *testing.T) {
	f := newFx(t)
	id, _ := f.mkKey("k")
	base := apiBase + "/keys/" + id

	if r := f.do("GET", base+"/policy", nil); strings.TrimSpace(string(r.Body)) != "{}" {
		t.Fatalf("empty policy = %s", r.Body)
	}
	f.must(f.do("PUT", base+"/policy", map[string]any{"allow": []string{"a/*"}, "rate_limits": map[string]any{"rpm": 10}}), 200)
	if r := f.do("GET", base+"/policy", nil); !strings.Contains(string(r.Body), `"rpm":10`) {
		t.Fatalf("policy = %s", r.Body)
	}
	for _, bad := range []map[string]any{{"alow": []string{"x"}}, {"rate_limits": map[string]any{"rpm": -1}}} {
		if r := f.do("PUT", base+"/policy", bad); r.Code != 400 {
			t.Errorf("%v = %d %s", bad, r.Code, r.Body)
		}
	}
	f.must(f.do("PUT", base+"/policy", map[string]any{}), 200)
	if r := f.do("GET", base+"/policy", nil); strings.TrimSpace(string(r.Body)) != "{}" {
		t.Fatalf("cleared policy = %s", r.Body)
	}

	f.must(f.do("PUT", base+"/budgets/monthly", map[string]any{"limit_usd": 12.5}), 200)
	r := f.do("GET", base+"/budgets", nil)
	var list struct {
		Data []struct {
			Period   string  `json:"period"`
			LimitUSD float64 `json:"limit_usd"`
		} `json:"data"`
	}
	r.JSON(t, &list)
	if len(list.Data) != 1 || list.Data[0].Period != "monthly" || list.Data[0].LimitUSD != 12.5 {
		t.Fatalf("budgets = %s", r.Body)
	}
	for _, p := range []string{"yearly", "daily"} {
		body := map[string]any{"limit_usd": -1}
		if r := f.do("PUT", base+"/budgets/"+p, body); r.Code != 400 {
			t.Errorf("%s = %d", p, r.Code)
		}
	}
	f.must(f.do("DELETE", base+"/budgets/monthly", nil), 204)
	f.must(f.do("DELETE", base+"/budgets/monthly", nil), 404)

	o := f.seedOtherOrg()
	paths := []string{"/policy", "/budgets"}
	if slices.ContainsFunc(paths, func(p string) bool {
		return f.do("GET", apiBase+"/keys/"+o.keyID+p, nil).Code != 404
	}) {
		t.Error("another org's key is visible")
	}
}
