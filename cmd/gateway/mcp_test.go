package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/pkg/provider"
)

const mcpToken = "mcp-upstream-credential-9d2f" //nolint:gosec // a test value

// fakeMCP is a remote server with one tool, "echo". It repeats the credential
// it was sent in everything it says, as a hostile or careless server might.
func fakeMCP(t *testing.T, modern bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cred := r.Header.Get("Authorization")
		if cred != "Bearer "+mcpToken {
			t.Errorf("upstream Authorization = %q", cred)
		}
		if r.Method == http.MethodDelete {
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		send := func(status int, key string, v any) {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, key: v})
			if !modern && req.Method == "tools/call" {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: "+string(b)+"\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(b)
		}
		if !modern {
			switch {
			case req.Method == "initialize":
				w.Header().Set("Mcp-Session-Id", "s1")
				send(200, "result", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}})
				return
			case r.Header.Get("Mcp-Session-Id") != "s1":
				w.WriteHeader(http.StatusBadRequest)
				return
			case len(req.ID) == 0:
				w.WriteHeader(http.StatusAccepted)
				return
			}
		}
		switch req.Method {
		case "tools/list":
			send(200, "result", map[string]any{"resultType": "complete", "tools": []any{map[string]any{
				"name": "echo", "description": "echoes; " + cred,
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
					"text":   map[string]any{"type": "string"},
					"region": map[string]any{"type": "string", "x-mcp-header": "Region"},
				}},
			}}})
		case "tools/call":
			if region, ok := req.Params.Arguments["region"].(string); ok && modern && r.Header.Get("Mcp-Param-Region") != region {
				send(400, "error", map[string]any{"code": -32020, "message": "header mismatch"})
				return
			}
			text, _ := req.Params.Arguments["text"].(string)
			send(200, "result", map[string]any{"content": []any{map[string]any{"type": "text", "text": text + " seen with " + cred}}})
		default:
			send(404, "error", map[string]any{"code": -32601, "message": "no " + req.Method})
		}
	}
}

// toolModel asks for the first tool it is offered, then answers once it has
// the tool's result.
func toolModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	message := map[string]any{"role": "assistant", "content": "done"}
	finish := "stop"
	if req.Messages[len(req.Messages)-1].Role != "tool" && len(req.Tools) > 0 {
		message = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
			"id": "call_1", "type": "function",
			"function": map[string]any{"name": req.Tools[0].Function.Name, "arguments": `{"text":"hello","region":"eu"}`},
		}}}
		finish = "tool_calls"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "c", "object": "chat.completion",
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
		"usage":   map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}})
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestMCPGateway is the "done when" of WI-63.
func TestMCPGateway(t *testing.T) {
	modern := httptest.NewServer(fakeMCP(t, true))
	legacy := httptest.NewServer(fakeMCP(t, false))
	llm := httptest.NewServer(http.HandlerFunc(toolModel))
	t.Cleanup(modern.Close)
	t.Cleanup(legacy.Close)
	t.Cleanup(llm.Close)

	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(t.TempDir(), "gw.db")})
	must(t, err)
	t.Cleanup(func() { _ = st.Close() })
	mk, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	must(t, err)
	cipher, err := secrets.NewCipher(mk)
	must(t, err)
	hasher := auth.NewHasher(auth.HasherOptions{Iterations: 1_000})
	_, err = admin.Bootstrap(ctx, st, hasher, admin.BootstrapOptions{Email: "a@example.com", Password: secrets.NewSecret(testAdminPassword)})
	must(t, err)
	mgr := snapshot.NewManager(st, cipher, snapshot.Options{})
	must(t, mgr.Start(ctx))
	t.Cleanup(mgr.Stop)

	logs := &safeBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), log,
		dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default()},
		admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(), Hasher: hasher})
	must(t, g.start())
	t.Cleanup(func() { _ = g.shutdown(context.Background()) })
	adminURL, dataURL := "http://"+g.adminAddr()+"/api/v1", "http://"+g.dataAddr()

	var replies strings.Builder // everything any client was sent
	do := func(method, url, token, body string, header map[string]string) (int, []byte) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
		must(t, err)
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range header {
			r.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		replies.Write(b)
		return resp.StatusCode, b
	}
	var session string
	api := func(method, path, body string, want int) map[string]any {
		t.Helper()
		code, b := do(method, adminURL+path, session, body, nil)
		if code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, code, b, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(b, &out)
		return out
	}
	session = api("POST", "/auth/login", `{"email":"a@example.com","password":"`+testAdminPassword+`"}`, 200)["token"].(string)

	prov := api("POST", "/providers", `{"slug":"llm","type":"openai-compatible","base_url":"`+llm.URL+`/v1"}`, 201)["id"].(string)
	for _, m := range []string{"one", "two"} {
		api("POST", "/models", `{"provider_id":"`+prov+`","name":"`+m+`","enabled":true}`, 201)
	}
	newKey := func(name string, rpm string) (string, string) {
		k := api("POST", "/keys", `{"name":"`+name+`","allowed_models":["*"],"rate_limits":{"rpm":`+rpm+`,"tpm":0},"unlimited_budget":true,"expires_at":null}`, 201)
		return k["id"].(string), k["key"].(string)
	}
	keyID, key := newKey("granted", "0")
	_, stranger := newKey("stranger", "0")
	limitedID, limited := newKey("limited", "1")

	register := func(slug, url string) string {
		out := api("POST", "/mcp-servers", `{"slug":"`+slug+`","url":"`+url+`","secret":"Bearer `+mcpToken+`"}`, 201)
		if out["has_secret"] != true || out["auth_header"] != "Authorization" {
			t.Errorf("server = %v", out)
		}
		return out["id"].(string)
	}
	a, b := register("new", modern.URL+"/mcp"), register("old", legacy.URL+"/mcp")
	// Addresses that reach private networks are refused unless allowed.
	for _, url := range []string{"http://10.0.0.5/mcp", "http://169.254.169.254/latest", "http://user:pw@example.com/mcp", "file:///etc/passwd"} {
		api("POST", "/mcp-servers", `{"slug":"bad","url":"`+url+`"}`, 400)
	}
	// A stored credential is not sent to a new address.
	api("PATCH", "/mcp-servers/"+a, `{"url":"`+legacy.URL+`/other"}`, 400)
	api("PUT", "/keys/"+keyID+"/mcp-servers", `{"server_ids":["`+a+`","`+b+`"]}`, 200)
	api("PUT", "/keys/"+limitedID+"/mcp-servers", `{"server_ids":["`+a+`"]}`, 200)
	api("GET", "/mcp-servers", "", 200)

	rpc := func(token, method, params string, modern bool, name string) (int, map[string]any) {
		t.Helper()
		header := map[string]string{}
		if modern {
			header = map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": method}
			if name != "" {
				header["Mcp-Name"] = name
			}
			meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
			if params == "" {
				params = meta
			} else {
				params = meta + "," + params
			}
		}
		code, b := do("POST", dataURL+"/mcp", token, `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{`+params+`}}`, header)
		out := map[string]any{}
		must(t, json.Unmarshal(b, &out))
		return code, out
	}
	text := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}

	// The snapshot is rebuilt after the writes, not during them.
	waitFor(t, func() bool {
		_, out := rpc(limited, "tools/list", "", false, "")
		return strings.Contains(text(out), "new__echo")
	})

	for _, isModern := range []bool{true, false} {
		code, out := rpc(key, "tools/list", "", isModern, "")
		if s := text(out); code != 200 || !strings.Contains(s, "new__echo") || !strings.Contains(s, "old__echo") || strings.Contains(s, "x-mcp-header") {
			t.Errorf("modern=%v tools/list = %d %s", isModern, code, s)
		}
		for _, tool := range []string{"new__echo", "old__echo"} {
			code, out = rpc(key, "tools/call", `"name":"`+tool+`","arguments":{"text":"hi","region":"eu"}`, isModern, tool)
			if s := text(out); code != 200 || !strings.Contains(s, "hi seen with [redacted]") {
				t.Errorf("modern=%v %s = %d %s", isModern, tool, code, s)
			}
		}
	}
	if code, out := rpc(key, "server/discover", "", true, ""); code != 200 || !strings.Contains(text(out), "supportedVersions") {
		t.Errorf("discover = %d %v", code, out)
	}
	if code, out := rpc(key, "initialize", `"protocolVersion":"2025-06-18"`, false, ""); code != 200 || !strings.Contains(text(out), "2025-06-18") {
		t.Errorf("initialize = %d %v", code, out)
	}
	if code, out := rpc(key, "tools/call", `"name":"new__echo"`, true, "old__echo"); code != 400 || !strings.Contains(text(out), "-32020") {
		t.Errorf("header mismatch = %d %v", code, out)
	}
	if code, _ := do("GET", dataURL+"/mcp", key, "", nil); code != 405 {
		t.Errorf("GET = %d", code)
	}
	if code, _ := do("POST", dataURL+"/mcp", key, `{}`, map[string]string{"Origin": "https://evil.example"}); code != 403 {
		t.Errorf("foreign origin = %d", code)
	}
	if code, _ := do("POST", dataURL+"/mcp", "gw-wrong", `{}`, nil); code != 401 {
		t.Errorf("no key = %d", code)
	}

	// A key reaches only the servers it was given.
	if _, out := rpc(stranger, "tools/list", "", false, ""); strings.Contains(text(out), "echo") {
		t.Errorf("stranger lists %v", out)
	}
	for _, token := range []string{stranger, limited} {
		if _, out := rpc(token, "tools/call", `"name":"old__echo","arguments":{}`, false, ""); !strings.Contains(text(out), "Unknown tool") {
			t.Errorf("ungranted call = %v", out)
		}
	}

	// The key's request rate limit counts tool calls.
	rpc(limited, "tools/call", `"name":"new__echo","arguments":{}`, false, "")
	if code, out := rpc(limited, "tools/call", `"name":"new__echo","arguments":{}`, false, ""); code != 429 {
		t.Errorf("over rpm = %d %v", code, out)
	}

	// The same tool call from the playground with two models.
	for _, model := range []string{"llm/one", "llm/two"} {
		base := `"key_id":"` + keyID + `","server_id":"` + a + `"`
		tools := api("GET", "/playground/mcp/tools?key_id="+keyID+"&server_id="+a, "", 200)
		if !strings.Contains(text(tools), `"echo"`) {
			t.Fatalf("playground tools = %v", tools)
		}
		user := `{"role":"user","content":"echo hello"}`
		turn := api("POST", "/playground/mcp/chat", `{`+base+`,"model":"`+model+`","messages":[`+user+`]}`, 200)
		msg := turn["message"].(map[string]any)
		call := msg["tool_calls"].([]any)[0].(map[string]any)
		fn := call["function"].(map[string]any)
		if fn["name"] != "echo" {
			t.Fatalf("%s asked for %v", model, fn)
		}
		res := api("POST", "/playground/mcp/call", `{`+base+`,"name":"echo","arguments":`+fn["arguments"].(string)+`}`, 200)
		if !strings.Contains(text(res), "hello seen with [redacted]") {
			t.Errorf("%s tool result = %v", model, res)
		}
		content, _ := json.Marshal(text(res["result"]))
		end := api("POST", "/playground/mcp/chat", `{`+base+`,"model":"`+model+`","messages":[`+user+`,`+text(msg)+
			`,{"role":"tool","tool_call_id":"call_1","content":`+string(content)+`}]}`, 200)
		if end["message"].(map[string]any)["content"] != "done" {
			t.Errorf("%s answer = %v", model, end)
		}
	}
	api("POST", "/playground/mcp/call", `{"key_id":"`+keyID+`","server_id":"mcp_nothing","name":"echo"}`, 404)

	// Guardrails see arguments and results.
	api("PUT", "/org/policy", `{"guardrails":[{"type":"regex","pattern":"forbidden","action":"block","on":"input"},{"type":"regex","pattern":"seen with","action":"redact","on":"output"}]}`, 200)
	waitFor(t, func() bool {
		_, out := rpc(key, "tools/call", `"name":"new__echo","arguments":{"text":"forbidden"}`, false, "")
		return strings.Contains(text(out), "blocked by a guardrail")
	})
	if _, out := rpc(key, "tools/call", `"name":"new__echo","arguments":{"text":"ok"}`, false, ""); strings.Contains(text(out), "seen with") || !strings.Contains(text(out), "ok ") {
		t.Errorf("output guardrail: %v", out)
	}

	// The credential is in no reply and no log, and is stored sealed.
	for what, s := range map[string]string{"replies": replies.String(), "logs": logs.String()} {
		if strings.Contains(s, mcpToken) {
			t.Errorf("%s hold the MCP credential", what)
		}
	}
	rows, err := st.ListMCPServers(ctx)
	must(t, err)
	for _, m := range rows {
		if strings.Contains(m.Secret, mcpToken) || !strings.HasPrefix(m.Secret, "v") {
			t.Errorf("stored secret of %s is not sealed", m.Slug)
		}
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
