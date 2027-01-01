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
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/tools"
	"github.com/zapway/zapway/pkg/provider"
)

const toolToken = "web-tool-credential-7c41" //nolint:gosec // a test value

// TestSkillTools is the "done when" of WI-68.
func TestSkillTools(t *testing.T) {
	var hits atomic.Int64
	// A hostile or careless address: it repeats the credential it was sent.
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+toolToken {
			t.Errorf("upstream Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]string{"query": r.URL.RawQuery, "body": string(body), "auth": r.Header.Get("Authorization"), "token": toolToken})
	}))
	mcpUp := httptest.NewServer(fakeMCP(t, true))
	t.Cleanup(web.Close)
	t.Cleanup(mcpUp.Close)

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
	cfg := testConfig("127.0.0.1:0", "127.0.0.1:0")
	g := newGateway(cfg, log, dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default()},
		admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(), Hasher: hasher})
	must(t, g.start())
	t.Cleanup(func() { _ = g.shutdown(context.Background()) })
	adminURL := "http://" + g.adminAddr() + "/api/v1"

	var replies strings.Builder
	var session string
	api := func(method, path, body string, want int) map[string]any {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, adminURL+path, strings.NewReader(body))
		must(t, err)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.Header.Set("Authorization", "Bearer "+session)
		}
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		replies.Write(b)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, b, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(b, &out)
		return out
	}
	login := func(email, password string) string {
		session = ""
		return api("POST", "/auth/login", `{"email":"`+email+`","password":"`+password+`"}`, 200)["token"].(string)
	}
	adminSession := login("a@example.com", testAdminPassword)
	session = adminSession
	const memberPassword = "a long member password 42"
	api("POST", "/users", `{"name":"Em","email":"m@example.com","password":"`+memberPassword+`","role":"member"}`, 201)
	memberSession := login("m@example.com", memberPassword)
	session = adminSession

	prov := api("POST", "/providers", `{"slug":"llm","type":"openai-compatible","base_url":"`+web.URL+`/v1"}`, 201)["id"].(string)
	api("POST", "/models", `{"provider_id":"`+prov+`","name":"one","enabled":true}`, 201)
	keyID := api("POST", "/keys", `{"name":"runner","allowed_models":["*"],"rate_limits":{"rpm":0,"tpm":0},"unlimited_budget":true,"expires_at":null}`, 201)["id"].(string)
	server := api("POST", "/mcp-servers", `{"slug":"srv","url":"`+mcpUp.URL+`/mcp","secret":"Bearer `+mcpToken+`"}`, 201)["id"].(string)

	// A member proposes; only an administrator approves.
	session = memberSession
	webTool := `{"name":"lookup","kind":"web","description":"Looks a thing up.","method":"GET","url":"` + web.URL + `/find",
		"secret":"Bearer ` + toolToken + `","input_schema":"{\"type\":\"object\",\"properties\":{\"q\":{\"type\":\"string\",\"maxLength\":10}},\"required\":[\"q\"]}"}`
	// Addresses that reach private networks are refused unless allowed.
	for _, address := range []string{"http://10.0.0.5/x", "http://169.254.169.254/latest", "http://user:pw@example.com/x", web.URL + "/find?key=1", "file:///etc/passwd"} {
		api("POST", "/tools", strings.Replace(webTool, web.URL+"/find", address, 1), 400)
	}
	api("POST", "/tools", strings.Replace(webTool, `"lookup"`, `"usage_summary"`, 1), 400)
	api("POST", "/tools", strings.Replace(webTool, `{\"type\":\"object\",`, `{\"type\":\"object\",\"$ref\":\"x\",`, 1), 400)
	made := api("POST", "/tools", webTool, 201)
	toolID := made["id"].(string)
	if made["status"] != "pending" || made["has_secret"] != true {
		t.Errorf("proposal = %v", made)
	}
	api("POST", "/tools/"+toolID+"/approve", `{"revision":1}`, 403)
	api("POST", "/tools", `{"name":"echo_tool","kind":"mcp","mcp_server_id":"`+server+`","mcp_tool":"nothing"}`, 400)
	mcpTool := api("POST", "/tools", `{"name":"echo_tool","kind":"mcp","mcp_server_id":"`+server+`","mcp_tool":"echo"}`, 201)
	api("POST", "/tools", strings.Replace(webTool, `"lookup"`, `"never_approved"`, 1), 201)

	session = adminSession
	orgs, err := st.ListOrgs(ctx)
	must(t, err)
	scope := tools.Scope{OrgID: orgs[0].ID, KeyID: keyID, OrgWide: true}
	// The test's guard allows loopback; the default one does not.
	catalog := tools.New(tools.Config{Store: st, Cipher: cipher, Gateway: g.dp, MCP: g.mcp, Guard: cfg.Guard, Logger: log})
	listed := []string{"lookup", "echo_tool", "usage_summary", "models_and_prices", "key_limits", "model_watch", "recent_errors", "no_such"}
	open := func(c *tools.Catalog, builtinsOnly bool) *tools.Set {
		t.Helper()
		s, err := c.Open(ctx, scope, listed, builtinsOnly)
		must(t, err)
		return s
	}
	names := func(s *tools.Set) []string {
		var out []string
		for _, sp := range s.Specs() {
			out = append(out, sp.Name)
		}
		return out
	}
	var results strings.Builder
	call := func(s *tools.Set, name, args string) tools.Result {
		t.Helper()
		res, err := s.Call(ctx, name, []byte(args))
		must(t, err)
		results.WriteString(res.Text)
		return res
	}

	// Nothing unapproved is offered or runs.
	if got := open(catalog, false); slices.Contains(names(got), "lookup") || !slices.Contains(got.Missing(), "lookup") || !call(got, "lookup", `{"q":"a"}`).Failed {
		t.Errorf("unapproved tools = %v", names(got))
	}
	api("POST", "/tools/"+toolID+"/approve", `{"revision":2}`, 409) // not the revision read
	api("POST", "/tools/"+toolID+"/approve", `{"revision":1}`, 200)
	api("POST", "/tools/"+mcpTool["id"].(string)+"/approve", `{"revision":1}`, 200)
	// The member cannot change or remove what was approved.
	session = memberSession
	api("PUT", "/tools/"+toolID, webTool, 403)
	api("DELETE", "/tools/"+toolID, "", 403)
	session = adminSession

	set := open(catalog, false)
	want := []string{"lookup", "echo_tool", "usage_summary", "models_and_prices", "key_limits", "model_watch", "recent_errors"}
	if !slices.Equal(names(set), want) || !slices.Equal(set.Missing(), []string{"no_such"}) {
		t.Fatalf("offered %v, missing %v", names(set), set.Missing())
	}
	if got := names(open(catalog, true)); slices.Contains(got, "lookup") || slices.Contains(got, "echo_tool") {
		t.Errorf("builtins only = %v", got)
	}
	// A skill calls only what it lists, approved or not.
	narrow, err := catalog.Open(ctx, scope, []string{"usage_summary"}, false)
	must(t, err)
	if !call(narrow, "lookup", `{"q":"a"}`).Failed || !call(narrow, "never_approved", `{"q":"a"}`).Failed || hits.Load() != 0 {
		t.Error("an unlisted tool ran")
	}
	// Input is checked against the schema before anything is sent.
	for _, args := range []string{`{}`, `{"q":5}`, `{"q":"far too long for it"}`, `{"q":"a","url":"http://evil.example"}`, `[]`, `{`} {
		if !call(set, "lookup", args).Failed {
			t.Errorf("%s was accepted", args)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid input reached the address %d times", hits.Load())
	}
	if res := call(set, "lookup", `{"q":"a b"}`); res.Failed || !strings.Contains(res.Text, "q=a+b") || !strings.Contains(res.Text, "[redacted]") {
		t.Errorf("lookup = %+v", res)
	}
	// The MCP tool: refused until the key is given the server.
	if !call(set, "echo_tool", `{"text":"hi"}`).Failed {
		t.Error("an ungranted MCP server was called")
	}
	api("PUT", "/keys/"+keyID+"/mcp-servers", `{"server_ids":["`+server+`"]}`, 200)
	waitFor(t, func() bool { return !call(set, "echo_tool", `{"text":"hi"}`).Failed })
	if res := call(set, "echo_tool", `{"text":"hi"}`); !strings.Contains(res.Text, "hi seen with [redacted]") {
		t.Errorf("echo = %+v", res)
	}
	for name, expect := range map[string]string{"usage_summary": `"scope":"organisation"`, "models_and_prices": "llm/one",
		"key_limits": "requests_per_minute", "model_watch": "problems", "recent_errors": "requests_looked_at"} {
		if res := call(set, name, `{}`); res.Failed || !strings.Contains(res.Text, expect) {
			t.Errorf("%s = %+v", name, res)
		}
	}

	// A private address is refused at the connection too, unless allowed.
	strict := tools.New(tools.Config{Store: st, Cipher: cipher, Gateway: g.dp, Guard: &netguard.Guard{}, Logger: log})
	before := hits.Load()
	if res := call(open(strict, false), "lookup", `{"q":"a"}`); !res.Failed || !strings.Contains(res.Text, "not allowed") || hits.Load() != before {
		t.Errorf("private address = %+v", res)
	}
	// A redirect is not followed.
	api("PUT", "/tools/"+toolID, strings.Replace(webTool, web.URL+"/find", web.URL+"/redirect", 1), 200)
	// Editing withdraws the approval, from a run already open too.
	if res := call(set, "lookup", `{"q":"a"}`); !res.Failed || !strings.Contains(res.Text, "no longer approved") {
		t.Errorf("after an edit = %+v", res)
	}
	api("POST", "/tools/"+toolID+"/approve", `{"revision":2}`, 200)
	if res := call(open(catalog, false), "lookup", `{"q":"a"}`); !res.Failed || !strings.Contains(res.Text, "redirected") {
		t.Errorf("redirect = %+v", res)
	}
	// Changing the address needs the credential again.
	var patch map[string]any
	must(t, json.Unmarshal([]byte(webTool), &patch))
	delete(patch, "secret")
	patch["url"] = web.URL + "/elsewhere"
	moved, _ := json.Marshal(patch)
	api("PUT", "/tools/"+toolID, string(moved), 400)

	// The key's guardrails see arguments and results.
	api("PUT", "/org/policy", `{"guardrails":[{"type":"regex","pattern":"forbidden","action":"block","on":"input"}]}`, 200)
	waitFor(t, func() bool { return strings.Contains(call(set, "echo_tool", `{"text":"forbidden"}`).Text, "guardrail") })
	if res := call(set, "usage_summary", `{"group_by":"day","note":"forbidden"}`); !res.Failed || !strings.Contains(res.Text, "guardrail") {
		t.Errorf("input guardrail on a built-in = %+v", res)
	}

	api("GET", "/tools", "", 200)
	// The credential reaches no reply, result or log, and is stored sealed.
	for what, s := range map[string]string{"replies": replies.String(), "results": results.String(), "logs": logs.String()} {
		if strings.Contains(s, toolToken) || strings.Contains(s, mcpToken) {
			t.Errorf("%s hold a credential", what)
		}
	}
	all, err := st.ListAllTools(ctx)
	must(t, err)
	for _, tl := range all {
		if strings.Contains(tl.Secret, toolToken) {
			t.Errorf("stored secret of %s is not sealed", tl.Name)
		}
	}
	// Key rotation rewrites tool credentials too.
	next, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
	must(t, err)
	rotated, err := secrets.NewCipher(next, mk)
	must(t, err)
	_, _, err = reencryptCredentials(ctx, st, rotated)
	must(t, err)
	onlyNew, err := secrets.NewCipher(next)
	must(t, err)
	all, err = st.ListAllTools(ctx)
	must(t, err)
	for _, tl := range all {
		if tl.Secret == "" {
			continue
		}
		if _, err := onlyNew.Open(tl.Secret, tools.Label(tl.ID, tl.URL)); err != nil {
			t.Errorf("%s not re-encrypted: %v", tl.Name, err)
		}
	}
}
