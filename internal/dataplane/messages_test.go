package dataplane

// /v1/messages on the registered routes, shaped like Claude Code's requests.
// Bedrock is faked from the documented wire format; it is not the real service.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/smithy-go/eventstream"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
	_ "github.com/zapway/zapway/providers/bedrock" // registers bedrock
)

type fakeBedrock struct {
	mu          sync.Mutex
	paths       []string
	bodies      []string
	events      []string // the next stream's Anthropic events
	countStatus int
}

func (f *fakeBedrock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.paths, f.bodies = append(f.paths, r.URL.Path), append(f.bodies, string(body))
	switch {
	case strings.HasSuffix(r.URL.Path, "/count-tokens"):
		if f.countStatus != 0 {
			w.Header().Set("x-amzn-errortype", "AccessDeniedException")
			w.WriteHeader(f.countStatus)
			_, _ = io.WriteString(w, `{"message":"no"}`)
			return
		}
		_, _ = io.WriteString(w, `{"inputTokens":4321}`)
	case strings.HasSuffix(r.URL.Path, "/invoke-with-response-stream"):
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		enc := eventstream.NewEncoder()
		for _, ev := range f.events {
			var m eventstream.Message
			m.Headers.Set(":message-type", eventstream.StringValue("event"))
			m.Headers.Set(":event-type", eventstream.StringValue("chunk"))
			m.Payload, _ = json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(ev))})
			_ = enc.Encode(w, m)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeBedrock) last() (path, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) == 0 {
		return "", ""
	}
	return f.paths[len(f.paths)-1], f.bodies[len(f.bodies)-1]
}

// claudeEnv serves the alias "claude-sonnet-4-6" from a fake Bedrock.
func claudeEnv(t *testing.T) (*env, *fakeBedrock, *httptest.Server) {
	t.Helper()
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	fake := &fakeBedrock{}
	up := httptest.NewServer(fake)
	t.Cleanup(up.Close)
	p, err := e.st.CreateProvider(t.Context(), store.Provider{OrgID: e.orgID, Slug: "br", Type: "bedrock", Name: "br",
		BaseURL: up.URL, Settings: json.RawMessage(`{"region":"us-east-1"}`), Enabled: true})
	must(t, err)
	_, err = e.st.CreateModel(t.Context(), store.Model{ProviderID: p.ID, Name: "sonnet", UpstreamID: "us.anthropic.claude-sonnet-4-6", Enabled: true,
		PricingOverride: json.RawMessage(`{"input_per_mtok":3,"output_per_mtok":15}`)})
	must(t, err)
	e.rebuild()
	e.addCredential("br", "k", `{"access_key_id":"AKIDEXAMPLE","secret_access_key":"not-a-real-key"}`, 1)
	e.setAlias("claude-sonnet-4-6", e.setConfig("claude", `{"strategy":{"mode":"single"},"targets":[{"model":"br/sonnet"}]}`))
	srv := httptest.NewServer(New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm}).Handler())
	t.Cleanup(srv.Close)
	return e, fake, srv
}

const (
	claudeBetas = "claude-code-20250219,interleaved-thinking-2025-05-14,context-1m-2025-08-07,effort-2025-11-24"
	claudeTools = `"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object"}}]`
	claudeHead  = `{"model":"claude-sonnet-4-6","max_tokens":32000,"stream":true,"thinking":{"type":"adaptive"},"metadata":{"user_id":"u"},` +
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc","cache_control":{"type":"ephemeral"}}],` + claudeTools + `,`
	firstTurn  = claudeHead + `"messages":[{"role":"user","content":[{"type":"text","text":"list files"}]}]}`
	secondTurn = claudeHead + `"messages":[{"role":"user","content":[{"type":"text","text":"list files"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"use ls","signature":"EqQBsig+/="},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a.go"}]}]}`
)

func TestMessagesClaudeCodeThinkingAcrossTurnsOnBedrock(t *testing.T) {
	e, fake, srv := claudeEnv(t)
	send := func(body string, events ...string) (*reply, string) {
		t.Helper()
		fake.events = events
		// Claude Code with ANTHROPIC_API_KEY: x-api-key only, and ?beta=true.
		r := e.doPathCtx(t.Context(), srv, "", http.MethodPost, "/v1/messages?beta=true", body,
			"x-api-key", e.token, "anthropic-version", "2023-06-01", "anthropic-beta", claudeBetas)
		return r, readAll(t, r.Body)
	}
	start := `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":100,"output_tokens":1,"cache_read_input_tokens":20}}}`
	stop := `{"type":"message_stop"}`

	r, got := send(firstTurn, start,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"use ls"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBsig+/="}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":40}}`, stop)
	if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %s", r.StatusCode, got)
	}
	for _, want := range []string{"event: message_start", `"signature":"EqQBsig+/="`, `"type":"tool_use"`, "event: message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("stream lacks %q: %s", want, got)
		}
	}
	if !strings.Contains(r.Header.Get(headerWarning), warnBetas) {
		t.Fatalf("warnings %v", r.Header.Values(headerWarning))
	}
	ev := e.events.next(t)
	if ev.Outcome != telemetry.OutcomeOK || ev.Usage.PromptTokens != 120 || ev.Usage.CompletionTokens != 40 || !ev.Priced {
		t.Fatalf("event %+v", ev)
	}

	r, got = send(secondTurn, start,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"one file"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`, stop)
	if r.StatusCode != http.StatusOK || !strings.Contains(got, "one file") {
		t.Fatalf("%d %s", r.StatusCode, got)
	}
	path, body := fake.last()
	if path != "/model/us.anthropic.claude-sonnet-4-6/invoke-with-response-stream" {
		t.Fatalf("path %s", path)
	}
	for _, want := range []string{`"signature":"EqQBsig+/="`, `"thinking":{"type":"adaptive"}`, `"cache_control":{"type":"ephemeral"}`,
		`"tool_use_id":"toolu_1"`, `"anthropic_version":"bedrock-2023-05-31"`, `"anthropic_beta":["interleaved-thinking-2025-05-14","effort-2025-11-24"]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("upstream body lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, `"model"`) || strings.Contains(body, `"stream"`) || strings.Contains(body, "context-1m") {
		t.Fatalf("upstream body %s", body)
	}
}

func TestMessagesCountTokens(t *testing.T) {
	e, fake, srv := claudeEnv(t)
	body := `{"model":"claude-sonnet-4-6","system":"sys",` + claudeTools + `,"messages":[{"role":"user","content":"list files"}]}`
	count := func() (int, string) {
		t.Helper()
		r := e.doPath(srv, http.MethodPost, "/v1/messages/count_tokens?beta=true", body, "anthropic-beta", claudeBetas)
		return r.StatusCode, readAll(t, r.Body)
	}
	if code, got := count(); code != http.StatusOK || got != `{"input_tokens":4321}` {
		t.Fatalf("%d %s", code, got)
	}
	path, sent := fake.last()
	var wrapped struct {
		Input struct {
			InvokeModel struct {
				Body []byte `json:"body"`
			} `json:"invokeModel"`
		} `json:"input"`
	}
	must(t, json.Unmarshal([]byte(sent), &wrapped))
	inner := wrapped.Input.InvokeModel.Body
	if path != "/model/anthropic.claude-sonnet-4-6/count-tokens" || !bytes.Contains(inner, []byte(`"max_tokens":1`)) ||
		!bytes.Contains(inner, []byte(`"Bash"`)) || bytes.Contains(inner, []byte(`"model"`)) {
		t.Fatalf("%s %s", path, inner)
	}
	if ev := e.events.next(t); ev.Outcome != telemetry.OutcomeOK || ev.Usage.TotalTokens != 0 || ev.CostNanoUSD != 0 {
		t.Fatalf("event %+v", ev)
	}

	fake.countStatus = http.StatusForbidden
	if code, got := count(); code != http.StatusOK || !strings.HasPrefix(got, `{"input_tokens":`) || strings.Contains(got, "4321") {
		t.Fatalf("estimate: %d %s", code, got)
	}

	e.keyPolicy(`{"rate_limits":{"rpm":1}}`)
	first, _ := count()
	second, got := count()
	if first != http.StatusOK || second != http.StatusTooManyRequests || !strings.Contains(got, "rate_limit_error") {
		t.Fatalf("rpm: %d then %d %s", first, second, got)
	}
}

func TestMessagesRestrictions(t *testing.T) {
	e, fake, srv := claudeEnv(t)
	send := func(path, body string, hdr ...string) (int, string) {
		t.Helper()
		r := e.doPath(srv, http.MethodPost, path, body, hdr...)
		return r.StatusCode, readAll(t, r.Body)
	}
	search := `{"model":"claude-sonnet-4-6","max_tokens":64,"stream":true,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"go"}]}`
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		code, got := send(path, search)
		if code != http.StatusBadRequest || !strings.Contains(got, "Input tag 'web_search_20250305'") || !strings.Contains(got, `"type":"error"`) {
			t.Fatalf("%s: %d %s", path, code, got)
		}
	}
	if path, _ := fake.last(); path != "" {
		t.Fatalf("upstream was called: %s", path)
	}
	e.keyPolicy(`{"extra_fields":["tool:web_search","beta:context-1m"]}`)
	fake.events = []string{`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`, `{"type":"message_stop"}`}
	if code, got := send("/v1/messages", search, "anthropic-beta", "context-1m-2025-08-07"); code != http.StatusOK {
		t.Fatalf("permitted: %d %s", code, got)
	}
	if _, body := fake.last(); !strings.Contains(body, "web_search_20250305") || !strings.Contains(body, "context-1m-2025-08-07") {
		t.Fatalf("not forwarded: %s", body)
	}

	// Error types are Anthropic's.
	r := e.doPathCtx(t.Context(), srv, "wrong", http.MethodPost, "/v1/messages", search)
	if got := readAll(t, r.Body); r.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(got, `{"type":"error","error":{"type":"authentication_error"`) {
		t.Fatalf("401: %d %s", r.StatusCode, got)
	}
	if code, got := send("/v1/messages", `{"model":"br/nope","max_tokens":1,"messages":[]}`); code != http.StatusNotFound || !strings.Contains(got, "not_found_error") {
		t.Fatalf("404: %d %s", code, got)
	}
	// A claude.ai bearer token beside the gateway key in x-api-key.
	r = e.doPathCtx(t.Context(), srv, "sk-ant-oat-other", http.MethodGet, "/v1/models", "", "x-api-key", e.token)
	if got := readAll(t, r.Body); r.StatusCode != http.StatusOK || !strings.Contains(got, "claude-sonnet-4-6") {
		t.Fatalf("models: %d %s", r.StatusCode, got)
	}
}

func TestMessagesStrictClampLowersThinking(t *testing.T) {
	for _, tc := range []struct {
		limit int
		want  string
	}{
		{32000, `"budget_tokens":16000`},
		{2000, `"budget_tokens":1999`},
		{500, `"thinking":{"type":"disabled"}`},
	} {
		got, err := clampThinking([]byte(`{"thinking":{"type":"enabled","budget_tokens":16000}}`), tc.limit)
		must(t, err)
		if !strings.Contains(string(got), tc.want) {
			t.Errorf("%d: %s", tc.limit, got)
		}
	}
}

func TestMessagesTranslatedTarget(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(okChat), envOpts{})
	compat := e.addUpstream("compat", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"ls\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
			return
		}
		sseFrames(w, roleChunk, chunkJSON("hello"),
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, usageChunk, "[DONE]")
	})
	srv := httptest.NewServer(New(Deps{Snapshots: e.hold, Providers: e.reg, Usage: e.events, Admitter: e.adm}).Handler())
	t.Cleanup(srv.Close)

	body := strings.Replace(secondTurn, "claude-sonnet-4-6", "compat/m", 1)
	body = strings.Replace(body, `"signature":"EqQBsig+/="`, `"signature":""`, 1)
	r := e.doPath(srv, http.MethodPost, "/v1/messages", body)
	got := readAll(t, r.Body)
	want := []string{"event: message_start", `"text_delta"`, `"name":"Bash"`, `"input_json_delta"`, `"stop_reason":"tool_use"`, "event: message_stop"}
	rest := got
	for _, w := range want {
		i := strings.Index(rest, w)
		if i < 0 {
			t.Fatalf("stream lacks %q in order: %s", w, got)
		}
		rest = rest[i+len(w):]
	}
	for _, w := range []string{`"role":"system"`, `"role":"tool"`, `"tool_call_id":"toolu_1"`, `"arguments":"{\"command\":\"ls\"}"`} {
		if !strings.Contains(compat.lastBody(), w) {
			t.Fatalf("upstream body lacks %q: %s", w, compat.lastBody())
		}
	}
	if strings.Contains(compat.lastBody(), "cache_control") || strings.Contains(compat.lastBody(), "thinking") {
		t.Fatalf("upstream body %s", compat.lastBody())
	}

	r = e.doPath(srv, http.MethodPost, "/v1/messages", `{"model":"compat/m","max_tokens":64,"messages":[{"role":"user","content":"go"}]}`)
	got = readAll(t, r.Body)
	if r.StatusCode != http.StatusOK || !strings.Contains(got, `"stop_reason":"tool_use"`) ||
		!strings.Contains(got, `"input":{"command":"ls"}`) || !strings.Contains(got, `"input_tokens":11`) {
		t.Fatalf("%d %s", r.StatusCode, got)
	}

	// A document has no canonical form: the translated target is not called.
	calls := compat.calls.Load()
	r = e.doPath(srv, http.MethodPost, "/v1/messages", `{"model":"compat/m","max_tokens":64,"messages":[{"role":"user","content":[{"type":"document","source":{}}]}]}`)
	if got := readAll(t, r.Body); r.StatusCode != http.StatusBadRequest || compat.calls.Load() != calls {
		t.Fatalf("%d %s", r.StatusCode, got)
	}
}
