package dataplane

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/store"
)

const (
	leakMail   = "jane.doe@example.com"
	mailRules  = `{"guardrails":[{"type":"pii","entities":["email"],"action":"redact"}]}`
	blockRules = `{"guardrails":[{"type":"blocked_words","words":["tundra"],"action":"block"}]}`
)

// assertNoLeak fails when secret reached the logs or the usage event.
func assertNoLeak(t *testing.T, e *env, secret string, trace ...[]byte) {
	t.Helper()
	if strings.Contains(e.logs.String(), secret) {
		t.Errorf("matched content was logged: %s", e.logs.String())
	}
	for _, b := range trace {
		if strings.Contains(string(b), secret) {
			t.Errorf("matched content is in the request log: %s", b)
		}
	}
}

// pieces cuts s into parts of n bytes, so that a match spans several chunks.
func pieces(s string, n int) []string {
	var out []string
	for i := 0; i < len(s); i += n {
		out = append(out, s[i:min(i+n, len(s))])
	}
	return out
}

var leakySentence = strings.Repeat("padding ", 60) + "write to " + leakMail + " today"

// deltaText joins the values of a JSON string field across an SSE stream.
func deltaText(stream, field string) string {
	var b strings.Builder
	for _, part := range strings.Split(stream, `"`+field+`":"`)[1:] {
		v, _, _ := strings.Cut(part, `"`)
		b.WriteString(v)
	}
	return b.String()
}

// The "done when" of WI-37 on the chat surface.
func TestGuardrailRedactsChatStreamAcrossChunks(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		frames := []string{roleChunk}
		for _, p := range pieces(leakySentence, 3) {
			frames = append(frames, chunkJSON(p))
		}
		sseFrames(w, append(frames, finishChunk, usageChunk, "[DONE]")...)
	}), envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"tracing":true,"guardrails":[{"type":"pii","entities":["email"],"action":"redact"}]}`)
	r := e.do(e.server(), chatBody("mock/gpt-test", `"stream":true,"stream_options":{"include_usage":true}`))
	got := readAll(t, r.Body)
	want := strings.Replace(leakySentence, leakMail, "[REDACTED_EMAIL]", 1)
	if text := deltaText(got, "content"); text != want {
		t.Fatalf("content %q", text)
	}
	if strings.Contains(got, "jane") || !strings.Contains(got, `"total_tokens":18`) || !strings.HasSuffix(got, "data: [DONE]\n\n") {
		t.Fatalf("stream %s", got)
	}
	ev := e.events.next(t)
	if ev.Tags[TagGuardrail] != "redacted" || ev.Usage.TotalTokens != 18 {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e, "jane", ev.Trace.Request, ev.Trace.Response)
	if !strings.Contains(e.logs.String(), `"rule":"key/pii#0"`) {
		t.Errorf("no verdict in the log: %s", e.logs.String())
	}
}

func TestGuardrailRedactsMessagesStreams(t *testing.T) {
	check := func(t *testing.T, e *env, got string) {
		t.Helper()
		want := strings.Replace(leakySentence, leakMail, "[REDACTED_EMAIL]", 1)
		if text := deltaText(got, "text"); text != want {
			t.Fatalf("text %q in %s", text, got)
		}
		stop := strings.LastIndex(got, "event: content_block_stop")
		if strings.Contains(got, "jane") || stop < strings.LastIndex(got, "today") || !strings.Contains(got, "event: message_stop") {
			t.Fatalf("stream %s", got)
		}
		if ev := e.events.next(t); ev.Tags[TagGuardrail] != "redacted" {
			t.Fatalf("event %+v", ev)
		}
		assertNoLeak(t, e, "jane")
	}
	t.Run("native", func(t *testing.T) {
		e, fake, srv := claudeEnv(t)
		e.setPolicy(store.ScopeOrg, e.orgID, mailRules)
		fake.events = []string{`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`}
		for _, p := range pieces(leakySentence, 4) {
			fake.events = append(fake.events, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+p+`"}}`)
		}
		fake.events = append(fake.events, `{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40}}`, `{"type":"message_stop"}`)
		r := e.doPath(srv, http.MethodPost, "/v1/messages", firstTurn)
		check(t, e, readAll(t, r.Body))
	})
	t.Run("translated", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			frames := []string{roleChunk}
			for _, p := range pieces(leakySentence, 5) {
				frames = append(frames, chunkJSON(p))
			}
			sseFrames(w, append(frames, finishChunk, usageChunk, "[DONE]")...)
		}), envOpts{})
		e.setPolicy(store.ScopeTeam, e.teamID, mailRules)
		r := e.doPath(e.server(), http.MethodPost, "/v1/messages",
			`{"model":"mock/gpt-test","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		check(t, e, readAll(t, r.Body))
	})
}

func TestGuardrailBlocksToolCallStreams(t *testing.T) {
	e, fake, srv := claudeEnv(t)
	e.setPolicy(store.ScopeKey, e.keyID, blockRules)
	fake.events = []string{`{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"cat tun"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"dra\"}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":40}}`, `{"type":"message_stop"}`}
	r := e.doPath(srv, http.MethodPost, "/v1/messages", firstTurn)
	got := readAll(t, r.Body)
	if strings.Contains(got, "cat") || strings.Contains(got, "dra") || !strings.Contains(got, `"stop_reason":"refusal"`) ||
		strings.Count(got, "event: content_block_stop") != 1 || strings.Count(got, "event: message_stop") != 1 {
		t.Fatalf("stream %s", got)
	}
	if ev := e.events.next(t); ev.Tags[TagGuardrail] != "terminated" {
		t.Fatalf("event %+v", ev)
	}
}

func TestGuardrailInput(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	up := e.addUpstream("g", okChat)
	e.setPolicy(store.ScopeKey, e.keyID, `{"tracing":true,"guardrails":[
		{"type":"pii","entities":["email"],"action":"redact"},{"type":"blocked_words","words":["tundra"],"action":"block"}]}`)
	srv := e.server()
	for _, tc := range []struct{ path, redact, block string }{
		{"/v1/chat/completions",
			`{"model":"g/m","messages":[{"role":"user","content":"` + leakMail + `"}]}`,
			`{"model":"g/m","messages":[{"role":"assistant","tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":"{\"q\":\"tundra\"}"}}]}]}`},
		{"/v1/messages",
			`{"model":"g/m","max_tokens":9,"system":"` + leakMail + `","messages":[{"role":"user","content":"hi"}]}`,
			`{"model":"g/m","max_tokens":9,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"tundra"}]}]}`},
		{"/v1/messages/count_tokens", "", `{"model":"g/m","messages":[{"role":"user","content":"tundra"}]}`},
		{"/v1/embeddings", "", `{"model":"g/m","input":["ok","the tundra"]}`},
	} {
		if tc.redact != "" {
			r := e.doPath(srv, http.MethodPost, tc.path, tc.redact)
			got := readAll(t, r.Body)
			if r.StatusCode != http.StatusOK || strings.Contains(up.lastBody(), "jane") || !strings.Contains(up.lastBody(), "REDACTED_EMAIL") {
				t.Fatalf("%s: %d %s, upstream got %s", tc.path, r.StatusCode, got, up.lastBody())
			}
			ev := e.events.next(t)
			if ev.Tags[TagGuardrail] != "redacted" || ev.Trace == nil || !strings.Contains(string(ev.Trace.Request), "REDACTED_EMAIL") {
				t.Fatalf("%s: event %+v", tc.path, ev)
			}
			assertNoLeak(t, e, "jane", ev.Trace.Request, ev.Trace.Response)
		}
		calls := up.calls.Load()
		r := e.doPath(srv, http.MethodPost, tc.path, tc.block)
		got := readAll(t, r.Body)
		if r.StatusCode != http.StatusBadRequest || !strings.Contains(got, "blocked by a guardrail") || up.calls.Load() != calls {
			t.Fatalf("%s: %d %s", tc.path, r.StatusCode, got)
		}
		ev := e.events.next(t)
		if ev.Tags[TagGuardrail] != "blocked" || ev.ErrorKind != "content_blocked" || ev.Trace != nil {
			t.Fatalf("%s: event %+v", tc.path, ev)
		}
		assertNoLeak(t, e, "tundra")
	}
}

func TestGuardrailBlocksReply(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, `{"tracing":true,"guardrails":[{"type":"regex","pattern":"`+sentinelReply+`","action":"block","on":"output"}]}`)
	srv := e.server()
	for path, want := range map[string]string{
		"/v1/chat/completions": `"finish_reason":"content_filter"`,
		"/v1/messages":         `"stop_reason":"refusal"`,
	} {
		r := e.doPath(srv, http.MethodPost, path, `{"model":"mock/gpt-test","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`)
		got := readAll(t, r.Body)
		if r.StatusCode != http.StatusOK || !strings.Contains(got, want) || strings.Contains(got, sentinelReply) {
			t.Fatalf("%s: %d %s", path, r.StatusCode, got)
		}
		ev := e.events.next(t)
		if ev.Tags[TagGuardrail] != "blocked" || ev.Trace != nil || ev.Usage.TotalTokens != 18 {
			t.Fatalf("%s: event %+v", path, ev)
		}
		assertNoLeak(t, e, sentinelReply)
	}
}

// A reply cached before a rule existed is still checked against it.
func TestGuardrailChecksCachedReply(t *testing.T) {
	e := newCacheEnv(t, `{"mode":"simple"}`)
	e.chat(e.token, "miss")
	e.setPolicy(store.ScopeKey, e.keyID, `{"guardrails":[{"type":"regex","pattern":"`+sentinelReply+`","action":"redact"}]}`)
	r := e.doPath(e.srv, http.MethodPost, "/v1/chat/completions", chatBody("cached", ""))
	got := readAll(t, r.Body)
	if r.Header.Get(headerCache) != "hit" || strings.Contains(got, sentinelReply) || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("cache %q: %s", r.Header.Get(headerCache), got)
	}
	if ev := e.events.next(t); ev.Tags[TagGuardrail] != "redacted" || ev.Tags[TagCache] != "hit" {
		t.Fatalf("event %+v", ev)
	}
	// An input rule added later rejects before the cache is read.
	e.setPolicy(store.ScopeKey, e.keyID, `{"guardrails":[{"type":"regex","pattern":"`+sentinelPrompt+`","action":"block"}]}`)
	e.send(e.token, "/v1/chat/completions", chatBody("cached", ""), http.StatusBadRequest, "")
	e.calls(1)
}

func TestGuardrailFailsClosed(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	up := e.addUpstream("g", okChat)
	srv := e.server()
	send := func(path, body string) (int, string) {
		r := e.doPath(srv, http.MethodPost, path, body)
		got := readAll(t, r.Body)
		e.events.next(t)
		return r.StatusCode, got
	}
	// A rule this build cannot run, as a later version might have stored it.
	e.setRawPolicy(store.ScopeOrg, e.orgID, `{"guardrails":[{"type":"llama_guard","action":"block"}]}`)
	if code, got := send("/v1/chat/completions", chatBody("g/m", "")); code != http.StatusInternalServerError || !strings.Contains(got, "policy_invalid") {
		t.Fatalf("%d %s", code, got)
	}
	e.setRawPolicy(store.ScopeOrg, e.orgID, blockRules)
	if code, got := send("/v1/embeddings", `{"model":"g/m","input":[1,2,3]}`); code != http.StatusBadRequest || !strings.Contains(got, "guardrail_unreadable") {
		t.Fatalf("%d %s", code, got)
	}
	if up.calls.Load() != 0 {
		t.Fatal("unchecked content reached the provider")
	}
}

// The playground runs the same pipeline, so it is checked too.
func TestGuardrailPlayground(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	e.setPolicy(store.ScopeKey, e.keyID, blockRules)
	gw := New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events})
	w := httptest.NewRecorder()
	ev, err := gw.RunPlayground(context.Background(), w, PlaygroundRequest{OrgID: e.orgID, KeyID: e.keyID,
		Chat: &canonical.ChatRequest{Model: "mock/gpt-test", Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent("tundra")}}}})
	must(t, err)
	body, _ := io.ReadAll(w.Result().Body)
	if ev.ErrorKind != "content_blocked" || w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s %+v", w.Code, body, ev)
	}
}
