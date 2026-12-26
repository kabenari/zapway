package dataplane

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

const (
	tokenPrice    = `{"input_per_mtok":2,"output_per_mtok":0}` //nolint:gosec // G101: a price, not a secret
	mapAnswers    = `"answers":{"q0":{"type":"noul","noul":0.9,"confidence":0.8},"q1":{"type":"choice","choice":"true","probabilities":{"true":0.7,"no":0.3},"confidence":0.6},"q2":{"type":"score","score":0.8,"probabilities":{"0":0.2,"1":0.8},"confidence":0.5}}`
	openAIAnswers = `"answers":[{"type":"predicate","name":"refund","probability":0.9},{"type":"choice","name":"topic","choice":true,"confidence":0.6,"probabilities":[{"value":true,"probability":0.7},{"value":"no","probability":0.3}]},{"type":"score","name":null,"score":0.8,"confidence":0.5,"probabilities":[{"label":"calm","value":0,"probability":0.2},{"label":"angry","value":1,"probability":0.8}]}]`
)

func decisionBody(model, input string) string {
	return `{"model":"` + model + `","input":` + input + `,"questions":[
{"type":"predicate","name":"refund","instructions":"Is a refund asked for?"},
{"type":"choice","name":"topic","instructions":"Damaged?","choices":[{"value":true},{"value":"no"}]},
{"type":"score","instructions":"How upset?","levels":[{"label":"calm"},{"label":"angry"}]}]}`
}

func decisionVendors(e *env) map[string]*vendor {
	return map[string]*vendor{
		"oa": e.addVendor("oa", "openai", "", tokenPrice, jsonReply(`{"model":"up",`+openAIAnswers+`,"usage":{"input_tokens":1000,"output_tokens":5,"total_tokens":1005}}`)),
		"gm": e.addVendor("gm", "gemini", "", tokenPrice, jsonReply(`{`+mapAnswers+`,"usage":{"total_input_tokens":1000,"total_output_tokens":5,"total_tokens":1005}}`)),
		"ts": e.addVendor("ts", "typesafe", "", tokenPrice, jsonReply(`{"model":"up",`+mapAnswers+`,"usage":{"input_tokens":1000,"output_tokens":5}}`)),
	}
}

// One request returns the same answer shape from each provider, with usage and
// cost recorded: 1000 input tokens at 2 USD per Mtok is 0.002 USD.
func TestDecisionsSameShapeFromEveryProvider(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	decisionVendors(e)
	srv := e.server()
	var want any
	for _, slug := range []string{"oa", "gm", "ts"} {
		resp := e.doPath(srv, http.MethodPost, "/v1/decisions", decisionBody(slug+"/m", `"It arrived broken."`))
		body := readAll(t, resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", slug, resp.StatusCode, body)
		}
		var out map[string]any
		must(t, json.Unmarshal([]byte(body), &out))
		if out["model"] != slug+"/m" || resp.Header.Get("x-gw-cost") != "0.002000000" {
			t.Errorf("%s: %s cost %q", slug, body, resp.Header.Get("x-gw-cost"))
		}
		if want == nil {
			want = out["answers"]
		} else if !reflect.DeepEqual(out["answers"], want) {
			t.Errorf("%s: answers differ: %s", slug, body)
		}
		ev := e.events.next(t)
		if ev.UsageSource != telemetry.UsageProvider || ev.Usage.PromptTokens != 1000 || ev.CostNanoUSD != 2_000_000 {
			t.Errorf("%s: event %+v", slug, ev)
		}
	}
}

// What a provider cannot take is refused, never dropped.
func TestDecisionsRefusals(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	vendors := decisionVendors(e)
	srv := e.server()
	image := `[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,aGk="}]}]`
	cases := []struct {
		name, body, code string
	}{
		{"image to a text-only provider", decisionBody("ts/m", image), "upstream_bad_request"},
		{"remote image", decisionBody("gm/m", strings.Replace(image, "data:image/png;base64,aGk=", "https://example.test/a.png", 1)), "upstream_bad_request"},
		{"system role", decisionBody("gm/m", `[{"role":"system","content":"x"}]`), "upstream_bad_request"},
		{"cache key", strings.Replace(decisionBody("gm/m", `"x"`), `"input"`, `"prompt_cache_key":"k","input"`, 1), "upstream_bad_request"},
		{"unknown question type", strings.Replace(decisionBody("oa/m", `"x"`), "predicate", "rank", 1), "invalid_request_error"},
		{"unknown field", strings.Replace(decisionBody("oa/m", `"x"`), `"input"`, `"temperature":1,"input"`, 1), "invalid_request_error"},
		{"chat-only provider", decisionBody("mock/gpt-test", `"x"`), "unsupported_capability"},
	}
	for _, tc := range cases {
		resp := e.doPath(srv, http.MethodPost, "/v1/decisions", tc.body)
		body := readAll(t, resp.Body)
		if resp.StatusCode != 400 || (tc.code != "invalid_request_error" && decodeErr(t, body).Error.Code != tc.code) {
			t.Errorf("%s: %d %s", tc.name, resp.StatusCode, body)
		}
	}
	for slug, v := range vendors {
		if v.calls() != 0 {
			t.Errorf("%s was called", slug)
		}
	}
	resp := e.doPath(srv, http.MethodPost, "/v1/decisions", decisionBody("gm/m", image))
	if body := readAll(t, resp.Body); resp.StatusCode != 200 {
		t.Fatalf("image: %d %s", resp.StatusCode, body)
	}
	if _, sent := vendors["gm"].last(); !strings.Contains(sent, `"mime_type":"image/png"`) {
		t.Errorf("sent %s", sent)
	}
}

func TestDecisionsUnderPolicy(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	v := e.addVendor("oa", "openai", "", "", jsonReply(`{}`))
	e.setBudget(store.ScopeKey, e.keyID, store.PeriodMonthly, 1_000_000_000, 0)
	srv := e.server()
	resp := e.doPath(srv, http.MethodPost, "/v1/decisions", decisionBody("oa/m", `"x"`))
	if body := readAll(t, resp.Body); resp.StatusCode != 403 || decodeErr(t, body).Error.Code != "model_unpriced" {
		t.Errorf("unpriced: %d %s", resp.StatusCode, body)
	}
	e.setPolicy(store.ScopeKey, e.keyID, blockRules)
	resp = e.doPath(srv, http.MethodPost, "/v1/decisions", decisionBody("oa/m", `"the tundra"`))
	if body := readAll(t, resp.Body); resp.StatusCode != 400 || decodeErr(t, body).Error.Code != "content_blocked" {
		t.Errorf("blocked input: %d %s", resp.StatusCode, body)
	}
	if v.calls() != 0 {
		t.Errorf("provider called %d times", v.calls())
	}
}
