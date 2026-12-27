package admin_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/netguard"
)

type modelTest struct {
	Status        string `json:"status"`
	Kind          string `json:"kind"`
	Message       string `json:"message"`
	ProviderError string `json:"provider_error"`
	Reply         string `json:"reply"`
	Latency       *int64 `json:"latency_ms"`
	Input         int    `json:"input_tokens"`
	Priced        bool   `json:"priced"`
	CostUSD       string `json:"cost_usd"`
}

// modelUpstream knows the models "good" and "text-embed", accepts one key, and
// answers "echo" with a rejection that repeats it.
func modelUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case key != upstreamSecret:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key: `+key+`"}}`) //nolint:gosec // G705: a fake upstream that echoes the key, to prove the gateway does not
		case r.URL.Path == "/v1/embeddings":
			_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],"model":"m","usage":{"prompt_tokens":2,"total_tokens":2}}`)
		case strings.Contains(string(body), `"good"`):
			_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"good","choices":[{"index":0,"message":{"role":"assistant","content":"hello there"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`)
		case strings.Contains(string(body), `"echo"`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"bad request from key `+key[:10]+`"}}`) //nolint:gosec // G705: see above
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"message":"The model does not exist","code":"model_not_found"}}`)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (f *fx) testModel(id string) modelTest {
	f.t.Helper()
	r := f.do("POST", apiBase+"/models/"+id+"/test", nil)
	f.must(r, 200)
	if strings.Contains(string(r.Body), "sk-") {
		f.t.Fatalf("a secret is in the reply: %s", r.Body)
	}
	var out modelTest
	r.JSON(f.t, &out)
	return out
}

func TestModelTest(t *testing.T) {
	f := newFx(t)
	up := modelUpstream(t)
	prov := f.mkUpstreamProvider("lab", up.URL, upstreamSecret)

	good := f.must(f.do("POST", apiBase+"/models", map[string]any{
		"provider_id": prov, "name": "good", "pricing_override": map[string]any{"input_per_mtok": 1, "output_per_mtok": 2},
	}), 201)
	got := f.testModel(good)
	if got.Status != "ok" || got.Kind != "chat" || got.Reply != "hello there" || got.Latency == nil ||
		!got.Priced || got.CostUSD != "0.002000000" || got.ProviderError != "" {
		t.Errorf("good model = %+v", got)
	}

	wrong := f.mkModel(prov, "no-such-model")
	got = f.testModel(wrong)
	if got.Status != "failed" || got.ProviderError != "The model does not exist" || !strings.Contains(got.Message, "404") {
		t.Errorf("wrong upstream id = %+v", got)
	}

	if got = f.testModel(f.mkModel(prov, "text-embed")); got.Status != "ok" || got.Kind != "embeddings" ||
		got.Reply != "A vector of 3 dimensions." || got.Input != 2 || got.Priced {
		t.Errorf("embedding model = %+v", got)
	}

	// A rejection that repeats part of the key is withheld.
	if got = f.testModel(f.mkModel(prov, "echo")); got.Status != "failed" || got.ProviderError != "" {
		t.Errorf("echoed key = %+v", got)
	}

	// An auth failure never forwards the provider's text.
	bad := f.mkUpstreamProvider("badkey", up.URL, "sk-wrong-not-real")
	if got = f.testModel(f.mkModel(bad, "good")); got.Status != "failed" || got.ProviderError != "" {
		t.Errorf("rejected key = %+v", got)
	}

	if r := f.do("POST", apiBase+"/models/nothing/test", nil); r.Code != 404 {
		t.Errorf("unknown model = %d, want 404", r.Code)
	}
	other := f.seedOtherOrg()
	if r := f.do("POST", apiBase+"/models/"+other.modelID+"/test", nil); r.Code != 404 {
		t.Errorf("another org's model = %d, want 404", r.Code)
	}
	for _, secret := range []string{upstreamSecret, "sk-wrong-not-real", "The model does not exist"} {
		if strings.Contains(f.logs.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}

func TestModelTestByRole(t *testing.T) {
	f := newFx(t)
	up := modelUpstream(t)
	id := f.mkModel(f.mkUpstreamProvider("lab", up.URL, upstreamSecret), "good")
	for _, role := range []string{"member", "viewer"} {
		_, tok := f.addUser(role+"@example.com", role)
		if r := f.as(tok, "POST", apiBase+"/models/"+id+"/test", nil); r.Code != 403 {
			t.Errorf("%s testing a model = %d %s, want 403", role, r.Code, r.Body)
		}
	}
}

// The test dials through the same guard as every other adapter call.
func TestModelTestKeepsAddressRules(t *testing.T) {
	up := modelUpstream(t)
	f := newFx(t)
	id := f.mkModel(f.mkUpstreamProvider("lab", up.URL, upstreamSecret), "good")

	// The same store behind a guard that allows no private host.
	f.h = admin.NewHandler(admin.Deps{Store: f.st, Cipher: f.cipher, Sessions: f.sessions, Guard: &netguard.Guard{}})
	got := f.testModel(id)
	if got.Status != "failed" || !strings.Contains(got.Message, "blocked") {
		t.Errorf("private address = %+v", got)
	}
}

func TestPlaygroundEmbeddingByRole(t *testing.T) {
	up := modelUpstream(t)
	p := newPgFx(t, pgOK)
	prov := p.mkUpstreamProvider("lab", up.URL, upstreamSecret)
	p.mkModel(prov, "text-embed")
	alice, aliceTok := p.addUser("alice@example.com", "member")
	_, viewerTok := p.addUser("viewer@example.com", "viewer")
	own := p.must(p.do("POST", apiBase+"/keys", keyBody("own", map[string]any{"user_id": alice})), 201)
	p.publish()

	run := func(tok, keyID, cfgID, model string) resp {
		return p.as(tok, "POST", apiBase+"/playground/embed", map[string]any{
			"key_id": keyID, "config_id": cfgID, "model": model, "input": "hello",
		})
	}
	r := run(aliceTok, own, "", "lab/text-embed")
	p.must(r, 200)
	var got struct {
		Dimensions int
		Preview    []float64
		Trace      pgTrace
	}
	r.JSON(t, &got)
	if got.Dimensions != 3 || len(got.Preview) != 3 || got.Trace.Outcome != "ok" || got.Trace.Usage.Prompt != 2 {
		t.Errorf("embedding = %s", r.Body)
	}
	if r := run(aliceTok, p.keyID, "", "lab/text-embed"); r.Code != 404 {
		t.Errorf("member spending the admin's key = %d, want 404", r.Code)
	}
	if r := run(aliceTok, "", p.cfgID, "lab/text-embed"); r.Code != 403 {
		t.Errorf("member running a config = %d, want 403", r.Code)
	}
	if r := run(viewerTok, own, "", "lab/text-embed"); r.Code != 403 {
		t.Errorf("viewer = %d, want 403", r.Code)
	}
	if r := run(p.token, p.keyID, "", "lab/nope"); r.Code < 400 || !strings.Contains(string(r.Body), `"error"`) {
		t.Errorf("unknown model = %d %s", r.Code, r.Body)
	}
}
