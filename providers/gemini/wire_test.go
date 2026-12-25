package gemini

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// chatReq decodes a canonical request from its JSON form.
func chatReq(t *testing.T, js string) *canonical.ChatRequest {
	t.Helper()
	var r canonical.ChatRequest
	if err := json.Unmarshal([]byte(js), &r); err != nil {
		t.Fatalf("bad test request: %v\n%s", err, js)
	}
	return &r
}

// assertJSON fails unless got and want hold the same JSON value.
func assertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("bad expectation: %v\n%s", err, want)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("JSON mismatch\n got: %s\nwant: %s", got, want)
	}
}

func TestBuildRequest(t *testing.T) {
	const user = `{"role":"user","content":"hi"}`
	const userOut = `{"role":"user","parts":[{"text":"hi"}]}`
	const toolTurn = `{"role":"user","content":"weather?"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_0","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"Paris\"}"}}]},
		{"role":"tool","tool_call_id":"call_0","content":%s}`
	toolResult := func(content string) string { return strings.Replace(toolTurn, "%s", content, 1) }
	msgs := func(m ...string) string {
		return `{"model":"gemini-test","messages":[` + strings.Join(m, ",") + `]}`
	}
	withExtra := func(extra string) string {
		return `{"model":"gemini-test",` + extra + `,"messages":[` + user + `]}`
	}
	// toolCallOut is the model turn the toolTurn assistant message becomes.
	const toolCallOut = `{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"Paris"}}}]}`
	const weatherUser = `{"role":"user","parts":[{"text":"weather?"}]}`

	tests := []struct {
		name string
		req  string
		want string // expected JSON body; empty means a bad_request error is expected
	}{
		{"system becomes systemInstruction",
			msgs(`{"role":"system","content":"be brief"}`, `{"role":"developer","content":"no emoji"}`, user),
			`{"systemInstruction":{"parts":[{"text":"be brief"},{"text":"no emoji"}]},"contents":[` + userOut + `]}`},
		{"system after a user turn is still hoisted",
			msgs(user, `{"role":"system","content":[{"type":"text","text":"late"}]}`),
			`{"systemInstruction":{"parts":[{"text":"late"}]},"contents":[` + userOut + `]}`},
		{"assistant maps to model role",
			msgs(user, `{"role":"assistant","content":"yo"}`, `{"role":"user","content":"again"}`),
			`{"contents":[` + userOut + `,{"role":"model","parts":[{"text":"yo"}]},{"role":"user","parts":[{"text":"again"}]}]}`},
		{"consecutive same-role turns merge",
			msgs(user, `{"role":"user","content":"there"}`, `{"role":"assistant","content":"a"}`, `{"role":"assistant","content":"b"}`),
			`{"contents":[{"role":"user","parts":[{"text":"hi"},{"text":"there"}]},{"role":"model","parts":[{"text":"a"},{"text":"b"}]}]}`},
		{"empty text parts are dropped",
			msgs(`{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"x"}]}`),
			`{"contents":[{"role":"user","parts":[{"text":"x"}]}]}`},
		{"unsupported role is bad_request", msgs(`{"role":"function","content":"x"}`), ""},
		{"cache_control is dropped",
			msgs(`{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}`),
			`{"contents":[` + userOut + `]}`},
		{"unknown user part type is bad_request",
			msgs(`{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]}`), ""},
		{"image part without image_url is bad_request", msgs(`{"role":"user","content":[{"type":"image_url"}]}`), ""},
		{"image in a system message is bad_request",
			msgs(`{"role":"system","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}`), ""},

		// Tool calls and results.
		{"functionCall args parsed and functionResponse name looked up from tool_call_id",
			msgs(toolResult(`"{\"temp\": 20}"`)),
			`{"contents":[` + weatherUser + `,` + toolCallOut + `,{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"temp":20}}}]}]}`},
		{"non-object tool result wrapped",
			msgs(toolResult(`"sunny"`)),
			`{"contents":[` + weatherUser + `,` + toolCallOut + `,{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"result":"sunny"}}}]}]}`},
		{"array tool result wrapped as text",
			msgs(toolResult(`"[1, 2]"`)),
			`{"contents":[` + weatherUser + `,` + toolCallOut + `,{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"result":"[1, 2]"}}}]}]}`},
		{"unknown tool_call_id is bad_request",
			msgs(user, `{"role":"tool","tool_call_id":"nope","content":"x"}`), ""},
		{"tool result before its call is bad_request",
			msgs(`{"role":"tool","tool_call_id":"call_0","content":"x"}`,
				`{"role":"assistant","tool_calls":[{"id":"call_0","type":"function","function":{"name":"f","arguments":"{}"}}]}`), ""},
		{"parallel results merge into one user turn",
			msgs(user,
				`{"role":"assistant","content":null,"tool_calls":[
					{"id":"call_0","type":"function","function":{"name":"a","arguments":"{}"}},
					{"id":"call_1","type":"function","function":{"name":"b","arguments":"{\"x\":1}"}}]}`,
				`{"role":"tool","tool_call_id":"call_1","content":"{\"r\":2}"}`,
				`{"role":"tool","tool_call_id":"call_0","content":"{\"r\":1}"}`),
			`{"contents":[` + userOut + `,{"role":"model","parts":[{"functionCall":{"name":"a","args":{}}},{"functionCall":{"name":"b","args":{"x":1}}}]},
				{"role":"user","parts":[{"functionResponse":{"name":"b","response":{"r":2}}},{"functionResponse":{"name":"a","response":{"r":1}}}]}]}`},
		{"empty tool arguments become {}",
			msgs(`{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":""}}]}`),
			`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]}]}`},
		{"invalid tool arguments are bad_request",
			msgs(`{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{not json"}}]}`), ""},
		{"non-object tool arguments are bad_request",
			msgs(`{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"[1]"}}]}`), ""},

		// Images.
		{"inlineData for data URL",
			msgs(`{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}`),
			`{"contents":[{"role":"user","parts":[{"text":"look"},{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]}]}`},
		{"fileData for https URL with known extension",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.test/a/pic.JPG?v=1"}}]}`),
			`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/jpeg","fileUri":"https://example.test/a/pic.JPG?v=1"}}]}]}`},
		{"fileData for http webp URL",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"http://example.test/p.webp"}}]}`),
			`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/webp","fileUri":"http://example.test/p.webp"}}]}]}`},
		{"unknown extension is bad_request",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.test/pic.bmp"}}]}`), ""},
		{"URL without extension is bad_request",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.test/pic"}}]}`), ""},
		{"non-base64 data URL is bad_request",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png,AAAA"}}]}`), ""},
		{"data URL without payload is bad_request",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,"}}]}`), ""},
		{"other URL scheme is bad_request",
			msgs(`{"role":"user","content":[{"type":"image_url","image_url":{"url":"file:///etc/pic.png"}}]}`), ""},

		// Thought signatures.
		{"thought signature sent back verbatim on the function call",
			msgs(user, `{"role":"assistant","content":"ok",
				"reasoning_blocks":[{"type":"thinking","text":"hmm","signature":"sigT"},{"type":"reasoning","data":"sigF"}],
				"tool_calls":[{"id":"call_0","type":"function","function":{"name":"f","arguments":"{}"}}]}`),
			`{"contents":[` + userOut + `,{"role":"model","parts":[
				{"text":"hmm","thought":true,"thoughtSignature":"sigT"},
				{"text":"ok"},
				{"functionCall":{"name":"f","args":{}},"thoughtSignature":"sigF"}]}]}`},
		{"thought signature sent back on the text part",
			msgs(user, `{"role":"assistant","content":"ok","reasoning_blocks":[{"type":"reasoning","data":"sigX"}]}`),
			`{"contents":[` + userOut + `,{"role":"model","parts":[{"text":"ok","thoughtSignature":"sigX"}]}]}`},
		{"thought signature alone gets a part of its own",
			msgs(user, `{"role":"assistant","content":null,"reasoning_blocks":[{"type":"reasoning","data":"sigX"}]}`),
			`{"contents":[` + userOut + `,{"role":"model","parts":[{"text":"","thoughtSignature":"sigX"}]}]}`},
		{"empty thinking block is not sent",
			msgs(user, `{"role":"assistant","content":"ok","reasoning_blocks":[{"type":"thinking","text":""}]}`),
			`{"contents":[` + userOut + `,{"role":"model","parts":[{"text":"ok"}]}]}`},

		// Generation config.
		{"no generationConfig when nothing is set", msgs(user), `{"contents":[` + userOut + `]}`},
		{"generation config mapping",
			withExtra(`"max_tokens":10,"max_completion_tokens":20,"temperature":0.5,"top_p":0.9,"stop":["a","b"],"n":2,"seed":7,"presence_penalty":0.25,"frequency_penalty":0.5,"top_k":40`),
			`{"contents":[` + userOut + `],"generationConfig":{"maxOutputTokens":20,"temperature":0.5,"topP":0.9,"topK":40,
				"stopSequences":["a","b"],"candidateCount":2,"seed":7,"presencePenalty":0.25,"frequencyPenalty":0.5}}`},
		{"max_tokens alone", withExtra(`"max_tokens":10`), `{"contents":[` + userOut + `],"generationConfig":{"maxOutputTokens":10}}`},
		{"stop as a single string", withExtra(`"stop":"END"`), `{"contents":[` + userOut + `],"generationConfig":{"stopSequences":["END"]}}`},
		{"temperature zero is sent", withExtra(`"temperature":0`), `{"contents":[` + userOut + `],"generationConfig":{"temperature":0}}`},
		{"top_k must be an integer", withExtra(`"top_k":"many"`), ""},
		{"reasoning budget", withExtra(`"reasoning":{"budget_tokens":2048}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":2048,"includeThoughts":true}}}`},
		{"reasoning budget zero", withExtra(`"reasoning":{"budget_tokens":0}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":0,"includeThoughts":true}}}`},
		{"reasoning budget dynamic", withExtra(`"reasoning":{"budget_tokens":-1}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":-1,"includeThoughts":true}}}`},
		{"reasoning effort low", withExtra(`"reasoning":{"effort":"low"}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":1024,"includeThoughts":true}}}`},
		{"reasoning effort medium", withExtra(`"reasoning":{"effort":"medium"}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":8192,"includeThoughts":true}}}`},
		{"reasoning effort high", withExtra(`"reasoning":{"effort":"high"}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":24576,"includeThoughts":true}}}`},
		{"budget wins over effort", withExtra(`"reasoning":{"effort":"high","budget_tokens":100}`),
			`{"contents":[` + userOut + `],"generationConfig":{"thinkingConfig":{"thinkingBudget":100,"includeThoughts":true}}}`},
		{"empty reasoning object sets nothing", withExtra(`"reasoning":{}`), `{"contents":[` + userOut + `]}`},
		{"unknown effort is bad_request", withExtra(`"reasoning":{"effort":"extreme"}`), ""},
		{"budget below -1 is bad_request", withExtra(`"reasoning":{"budget_tokens":-2}`), ""},

		// Structured output.
		{"response_format text sets nothing", withExtra(`"response_format":{"type":"text"}`), `{"contents":[` + userOut + `]}`},
		{"json_object", withExtra(`"response_format":{"type":"json_object"}`),
			`{"contents":[` + userOut + `],"generationConfig":{"responseMimeType":"application/json"}}`},
		{"json_schema", withExtra(`"response_format":{"type":"json_schema","json_schema":{"name":"n","strict":true,"schema":{"type":"object","properties":{"a":{"type":"string"}}}}}`),
			`{"contents":[` + userOut + `],"generationConfig":{"responseMimeType":"application/json","responseJsonSchema":{"type":"object","properties":{"a":{"type":"string"}}}}}`},
		{"json_schema without a schema", withExtra(`"response_format":{"type":"json_schema","json_schema":{"name":"n"}}`),
			`{"contents":[` + userOut + `],"generationConfig":{"responseMimeType":"application/json"}}`},
		{"unknown response_format type is bad_request", withExtra(`"response_format":{"type":"xml"}`), ""},
		{"response_format not an object is bad_request", withExtra(`"response_format":"json"`), ""},

		// Tools.
		{"tools become one functionDeclarations entry and strict is dropped",
			withExtra(`"tools":[
				{"type":"function","function":{"name":"get_weather","description":"d","strict":true,"parameters":{"type":"object","properties":{"city":{"type":"string"}}}}},
				{"type":"function","function":{"name":"ping"}}]`),
			`{"contents":[` + userOut + `],"tools":[{"functionDeclarations":[
				{"name":"get_weather","description":"d","parametersJsonSchema":{"type":"object","properties":{"city":{"type":"string"}}}},
				{"name":"ping"}]}]}`},
		{"non-function tool is bad_request", withExtra(`"tools":[{"type":"code_interpreter"}]`), ""},
		{"tool_choice auto", withExtra(`"tool_choice":"auto"`), `{"contents":[` + userOut + `],"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}}`},
		{"tool_choice none", withExtra(`"tool_choice":"none"`), `{"contents":[` + userOut + `],"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}}`},
		{"tool_choice required", withExtra(`"tool_choice":"required"`), `{"contents":[` + userOut + `],"toolConfig":{"functionCallingConfig":{"mode":"ANY"}}}`},
		{"tool_choice named function", withExtra(`"tool_choice":{"type":"function","function":{"name":"get_weather"}}`),
			`{"contents":[` + userOut + `],"toolConfig":{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["get_weather"]}}}`},
		{"tool_choice null sets nothing", withExtra(`"tool_choice":null`), `{"contents":[` + userOut + `]}`},
		{"unknown tool_choice string is bad_request", withExtra(`"tool_choice":"sometimes"`), ""},
		{"tool_choice object without a name is bad_request", withExtra(`"tool_choice":{"type":"function","function":{}}`), ""},
		{"tool_choice with another type is bad_request", withExtra(`"tool_choice":{"type":"allowed_tools"}`), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildRequest(chatReq(t, tc.req))
			if tc.want == "" {
				if gwerr.KindOf(err) != gwerr.KindBadRequest {
					t.Fatalf("err = %v, want KindBadRequest (body %s)", err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildRequest: %v", err)
			}
			assertJSON(t, got, tc.want)
			var top map[string]json.RawMessage
			if err := json.Unmarshal(got, &top); err != nil {
				t.Fatal(err)
			}
			if _, ok := top["model"]; ok {
				t.Errorf("body carries a model field: %s", got)
			}
		})
	}

	t.Run("path", func(t *testing.T) {
		v1beta, v1 := settings{APIVersion: "v1beta"}, settings{APIVersion: "v1"}
		paths := []struct {
			name   string
			model  string
			stream bool
			s      settings
			want   string // empty means bad_request
		}{
			{"chat", "gemini-2.5-flash", false, v1beta, "/v1beta/models/gemini-2.5-flash:generateContent"},
			{"stream uses :streamGenerateContent?alt=sse", "gemini-2.5-flash", true, v1beta, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"},
			{"api_version v1", "gemini-2.5-flash", false, v1, "/v1/models/gemini-2.5-flash:generateContent"},
			{"models/ prefix stripped", "models/gemini-2.5-flash", false, v1beta, "/v1beta/models/gemini-2.5-flash:generateContent"},
			{"model is path-escaped", "gem ini%1", false, v1beta, "/v1beta/models/gem%20ini%251:generateContent"},
			{"model with slash is bad_request", "google/gemini", false, v1beta, ""},
			{"models/ prefix then another slash is bad_request", "models/a/b", false, v1beta, ""},
			{"model with colon is bad_request", "gemini:embedContent", false, v1beta, ""},
			{"model with query is bad_request", "gemini?x=1", false, v1beta, ""},
			{"model with fragment is bad_request", "gemini#x", false, v1beta, ""},
			{"empty model is bad_request", "", false, v1beta, ""},
			{"bare models/ is bad_request", "models/", false, v1beta, ""},
		}
		for _, tc := range paths {
			t.Run(tc.name, func(t *testing.T) {
				got, err := buildPath(tc.model, tc.stream, tc.s)
				if tc.want == "" {
					if gwerr.KindOf(err) != gwerr.KindBadRequest {
						t.Fatalf("path %q err = %v, want KindBadRequest", got, err)
					}
					return
				}
				if err != nil || got != tc.want {
					t.Errorf("path = %q err=%v, want %q", got, err, tc.want)
				}
			})
		}
	})
}

func TestBuildRequestDoesNotMutate(t *testing.T) {
	const js = `{
		"model":"gemini-test",
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},
			{"role":"user","content":"b"},
			{"role":"assistant","content":"c","reasoning_blocks":[{"type":"thinking","text":"t","signature":"s"},{"type":"reasoning","data":"d"}],
				"tool_calls":[{"id":"call_0","type":"function","function":{"name":"f","arguments":"{ \"x\" : 1 }"}}]},
			{"role":"tool","tool_call_id":"call_0","content":"{ \"r\" : 1 }"},
			{"role":"tool","tool_call_id":"call_0","content":"plain"}
		],
		"max_tokens":5,"temperature":0.2,"stop":["x","y"],"n":2,"seed":3,"top_k":4,
		"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"x":{"type":"integer"}}}}}],
		"tool_choice":{"type":"function","function":{"name":"f"}},
		"response_format":{"type":"json_schema","json_schema":{"schema":{"type":"object"}}},
		"reasoning":{"effort":"low"}
	}`
	req := chatReq(t, js)
	before, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	pristine := chatReq(t, js)

	for range 2 { // twice: a fallback attempt reuses the same request
		if _, err := buildRequest(req); err != nil {
			t.Fatal(err)
		}
		if _, err := buildPath(req.Model, true, settings{APIVersion: "v1beta"}); err != nil {
			t.Fatal(err)
		}
		after, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("request changed\nbefore: %s\n after: %s", before, after)
		}
		if !reflect.DeepEqual(req, pristine) {
			t.Fatalf("request differs from a fresh decode\n got: %+v\nwant: %+v", req, pristine)
		}
	}
}
