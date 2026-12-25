package dataplane

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

const traceMarker = "bodymarker-7Q2"

// tracePolicies are the policy placements every surface is run under. want says
// whether bodies may be kept.
var tracePolicies = []struct {
	name           string
	org, team, key string
	want           bool
}{
	{"no policy", "", "", "", false},
	{"tracing off at key", `{"tracing":true}`, "", `{"tracing":false}`, false},
	{"org on", `{"tracing":true}`, "", "", true},
	{"team on", "", `{"tracing":true}`, "", true},
	{"key on", "", "", `{"tracing":true}`, true},
	{"zero retention at org", `{"zero_retention":true}`, `{"tracing":true}`, `{"tracing":true,"zero_retention":false}`, false},
	{"zero retention at team", `{"tracing":true}`, `{"zero_retention":true}`, `{"tracing":true}`, false},
	{"zero retention at key", `{"tracing":true}`, `{"tracing":true}`, `{"zero_retention":true}`, false},
}

func (e *env) applyPolicies(org, team, key string) {
	e.t.Helper()
	for _, p := range []struct {
		scope    store.ScopeType
		id, body string
	}{{store.ScopeOrg, e.orgID, org}, {store.ScopeTeam, e.teamID, team}, {store.ScopeKey, e.keyID, key}} {
		if p.body != "" {
			e.setPolicy(p.scope, p.id, p.body)
		}
	}
}

// checkTrace asserts what the event carries under the policy.
func checkTrace(t *testing.T, ev telemetry.Event, want bool, request, response string) {
	t.Helper()
	if !want {
		if ev.Trace != nil {
			t.Fatalf("bodies were captured: %q %q", ev.Trace.Request, ev.Trace.Response)
		}
		return
	}
	if ev.Trace == nil {
		t.Fatal("no trace")
	}
	if got := string(ev.Trace.Request); !strings.Contains(got, request) {
		t.Errorf("request = %q, want it to contain %q", got, request)
	}
	if got := string(ev.Trace.Response); !strings.Contains(got, response) {
		t.Errorf("response = %q, want it to contain %q", got, response)
	}
	all := string(ev.Trace.Request) + string(ev.Trace.Response)
	for _, secret := range []string{providerSecret, "Bearer ", "gw-"} {
		if strings.Contains(all, secret) {
			t.Errorf("trace holds a credential or header (%q)", secret)
		}
	}
}

func TestTraceCapture(t *testing.T) {
	chatReq := func(extra string) string {
		return `{"model":"mock/gpt-test","messages":[{"role":"user","content":"` + traceMarker + `"}]` + extra + `}`
	}
	for _, p := range tracePolicies {
		t.Run(p.name, func(t *testing.T) {
			e, _ := newChatEnv(t, okChat, envOpts{})
			e.addUpstream("sse", func(w http.ResponseWriter, _ *http.Request) {
				sseFrames(w, chunkJSON("pong-stream"), "[DONE]")
			})
			e.applyPolicies(p.org, p.team, p.key)
			srv := e.server()
			for _, c := range []struct{ name, body, response string }{
				{"chat", chatReq(""), `"choices"`},
				{"chat stream", strings.Replace(chatReq(`,"stream":true`), "mock/gpt-test", "sse/m", 1), "pong-stream"},
				{"refused", `{"model":"mock/nope","messages":[{"role":"user","content":"` + traceMarker + `"}]}`, `"error"`},
			} {
				readAll(t, e.do(srv, c.body).Body)
				t.Log(c.name)
				checkTrace(t, e.events.next(t), p.want, traceMarker, c.response)
			}
			r := e.doPath(srv, http.MethodPost, "/v1/embeddings", `{"model":"mock/gpt-test","input":"`+traceMarker+`"}`)
			readAll(t, r.Body)
			checkTrace(t, e.events.next(t), p.want, traceMarker, "")
			if strings.Contains(e.logs.String(), traceMarker) {
				t.Error("a body reached the logs")
			}
		})
	}
}

func TestTraceCaptureNativeSurfaces(t *testing.T) {
	body := func(model, path string, stream bool) string {
		s := ""
		if stream {
			s = `,"stream":true`
		}
		if path == "/v1/messages" {
			return `{"model":"` + model + `","max_tokens":64` + s + `,"messages":[{"role":"user","content":"` + traceMarker + `"}]}`
		}
		return `{"model":"` + model + `"` + s + `,"input":"` + traceMarker + `"}`
	}
	const messageStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_s\",\"usage\":{\"input_tokens\":1}}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	const responseStream = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_s\"}}\n\n"
	for _, p := range tracePolicies {
		for _, c := range []struct {
			name, typ, path, model, reply, want string
			stream                              bool
		}{
			{"messages", "anthropic", "/v1/messages", "nat/m", messageReply, "msg_up", false},
			{"messages stream", "anthropic", "/v1/messages", "nat/m", messageStream, "msg_s", true},
			{"responses", "openai", "/v1/responses", "nat/m", responseReply, "resp_up", false},
			{"responses stream", "openai", "/v1/responses", "nat/m", responseStream, "resp_s", true},
			{"translated", "anthropic", "/v1/messages", "compat/m", messageReply, "translated_for", false},
		} {
			t.Run(p.name+"/"+c.name, func(t *testing.T) {
				e, _, native := nativeEnv(t, c.typ, c.reply)
				e.applyPolicies(p.org, p.team, p.key)
				r := e.doPath(surfaceServer(e, fakeTranslator{}), http.MethodPost, c.path, body(c.model, c.path, c.stream))
				if got := readAll(t, r.Body); r.StatusCode != http.StatusOK {
					t.Fatalf("status %d: %s", r.StatusCode, got)
				}
				checkTrace(t, e.events.next(t), p.want, traceMarker, c.want)
				// zero_retention also tells a Responses provider to keep nothing.
				if c.path == "/v1/responses" {
					zero := strings.Contains(p.name, "zero retention")
					if got := strings.Contains(native.lastBody(), `"store":false`); got != zero {
						t.Errorf("store:false sent = %v, want %v: %s", got, zero, native.lastBody())
					}
				}
			})
		}
	}
}

func TestTracePlayground(t *testing.T) {
	for _, p := range tracePolicies {
		t.Run(p.name, func(t *testing.T) {
			e, _, g := playgroundEnv(t, usage3in1out)
			e.applyPolicies(p.org, p.team, p.key)
			req := e.playgroundRequest(e.keyID, "", "mock/gpt-test")
			_, ev := runPlay(t, e, g, req)
			checkTrace(t, ev, p.want, sentinelPrompt, "[DONE]")

			// A config run has no key or team: only the org's policy applies.
			cfg := e.setConfig("cfg", `{"targets":[{"model":"mock/gpt-test"}]}`)
			_, ev = runPlay(t, e, g, e.playgroundRequest("", cfg, "mock/gpt-test"))
			orgOn := strings.Contains(p.org, `"tracing":true`) && !strings.Contains(p.org, "zero_retention")
			checkTrace(t, ev, orgOn, sentinelPrompt, "[DONE]")
		})
	}
}

func TestTraceTruncatesBodies(t *testing.T) {
	e, _ := newChatEnv(t, okChat, envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"tracing":true}`)
	big := strings.Repeat("x", maxTraceBody+100)
	readAll(t, e.do(e.server(), `{"model":"mock/gpt-test","messages":[{"role":"user","content":"`+big+`"}]}`).Body)
	ev := e.events.next(t)
	if n := len(ev.Trace.Request); n != maxTraceBody+len(truncatedTag) || !strings.HasSuffix(string(ev.Trace.Request), truncatedTag) {
		t.Fatalf("request length %d", n)
	}
}

func TestRedactBody(t *testing.T) {
	const secret = "tok-SECRET"
	for name, in := range map[string]string{
		"messages mcp":   `{"mcp_servers":[{"type":"url","url":"https://x","authorization_token":"` + secret + `"}]}`,
		"responses mcp":  `{"tools":[{"type":"mcp","headers":{"Authorization":"Bearer ` + secret + `"}}]}`,
		"sse echo":       "event: response.created\ndata: {\"response\":{\"tools\":[{\"type\":\"mcp\",\"headers\":{\"X-Key\":\"" + secret + "\"}}]}}\n\n",
		"cut off":        `{"tools":[{"type":"mcp","headers":{"Authorization":"` + secret,
		"cut off sse":    "data: {\"tools\":[{\"type\":\"mcp\",\"authorization\":\"" + secret,
		"authorization":  `{"tools":[{"type":"mcp","authorization":"` + secret + `"}]}`,
		"nested in item": `{"input":[{"type":"mcp_approval_request","headers":{"a":"` + secret + `"}}]}`,
	} {
		if got := string(redactBody([]byte(in))); strings.Contains(got, secret) || !strings.Contains(got, redacted) {
			t.Errorf("%s: %s", name, got)
		}
	}
	for _, in := range []string{
		`{"messages":[{"role":"user","content":"my headers and authorization"}]}`,
		`{"tools":[{"type":"function","function":{"parameters":{"properties":{"headers":{"type":"object"}}}}}]}`,
		"data: [DONE]\n\n",
	} {
		if got := string(redactBody([]byte(in))); got != in {
			t.Errorf("changed %s to %s", in, got)
		}
	}
}
