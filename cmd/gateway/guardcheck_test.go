package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/auth"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store/sqlite"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

type (
	obj  = map[string]any
	list = []any
)

// checkService is an admin's fake checking service. It blocks text with BAD,
// replaces SWAP, answers nonsense for JUNK and never answers HANG.
type checkService struct {
	mu          sync.Mutex
	calls       map[string]int // by guardrail name
	seen        strings.Builder
	credentials []string
	cancelled   chan struct{}
}

func (s *checkService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Guardrail, Direction string
		Texts                []string
	}
	_ = json.Unmarshal(body, &req)
	all := strings.Join(req.Texts, "\n")
	s.mu.Lock()
	s.calls[req.Guardrail]++
	s.seen.WriteString(all + "\n")
	s.credentials = append(s.credentials, r.Header.Get("X-Check-Key"))
	s.mu.Unlock()
	switch {
	case strings.Contains(all, "HANG"):
		<-r.Context().Done()
		s.cancelled <- struct{}{}
	case strings.Contains(all, "JUNK"):
		_, _ = io.WriteString(w, "SERVICEWORDS cannot say")
	case strings.Contains(all, "BAD"):
		_, _ = io.WriteString(w, `{"action":"block"}`)
	case strings.Contains(all, "SWAP"):
		for i := range req.Texts {
			req.Texts[i] = strings.ReplaceAll(req.Texts[i], "SWAP", "DONE")
		}
		_ = json.NewEncoder(w).Encode(obj{"action": "replace", "texts": req.Texts})
	default:
		_, _ = io.WriteString(w, `{"action":"allow"}`)
	}
}

func (s *checkService) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[name]
}

func (s *checkService) received() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen.String()
}

// checkedModel is a provider that speaks the OpenAI and the Anthropic API. It
// answers with the reply registered under the last message; a judge's question
// gets a verdict.
type checkedModel struct {
	mu      sync.Mutex
	replies map[string]string
	got     []string
}

func (m *checkedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model    string
		Stream   bool
		Messages []struct {
			Role    string
			Content any
		}
	}
	switch r.URL.Path {
	case "/v1/audio/speech":
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = io.WriteString(w, "SOUND")
		return
	case "/v1/embeddings":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","model":"one","data":[{"object":"embedding","index":0,"embedding":[0.5]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
		return
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	last := ""
	if n := len(req.Messages); n > 0 {
		switch c := req.Messages[n-1].Content.(type) {
		case string:
			last = c
		case []any:
			for _, p := range c {
				text, _ := p.(obj)["text"].(string)
				last += text
			}
		}
	}
	m.mu.Lock()
	m.got = append(m.got, last)
	reply, ok := m.replies[last]
	m.mu.Unlock()
	switch {
	case req.Model == "judge" && strings.Contains(last, "BAD"):
		reply, ok = `{"verdict":"block"}`, true
	case req.Model == "judge":
		reply, ok = `{"verdict":"allow"}`, true
	}
	if !ok {
		reply = "fine"
	}
	quote := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	var pieces []string
	size := 3
	if len(reply) > 1000 {
		size = 200
	}
	for rest := []rune(reply); len(rest) > 0; {
		n := min(size, len(rest))
		pieces, rest = append(pieces, string(rest[:n])), rest[n:]
	}
	anthropic := r.URL.Path == "/v1/messages"
	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		if anthropic {
			_, _ = fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":%s}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`, quote(reply))
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"c","object":"chat.completion","model":"one","choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":1000,"total_tokens":2000}}`, quote(reply))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event, data string) {
		if anthropic {
			_, _ = fmt.Fprintf(w, "event: %s\n", event)
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		w.(http.Flusher).Flush()
		if size > 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if anthropic {
		send("message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`)
		send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		for _, p := range pieces {
			send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+quote(p)+`}}`)
		}
		send("content_block_stop", `{"type":"content_block_stop","index":0}`)
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`)
		send("message_stop", `{"type":"message_stop"}`)
		return
	}
	for _, p := range pieces {
		send("", `{"id":"c","object":"chat.completion.chunk","model":"one","choices":[{"index":0,"delta":{"content":`+quote(p)+`}}]}`)
	}
	if strings.HasPrefix(reply, "HANG") { // the client leaves first
		<-r.Context().Done()
		return
	}
	send("", `{"id":"c","object":"chat.completion.chunk","model":"one","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
	send("", "[DONE]")
}

func (m *checkedModel) set(name, reply string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replies[name] = reply
}

// asked counts the calls to the judge's model.
func (m *checkedModel) asked() (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, got := range m.got {
		if strings.HasPrefix(got, `{"direction"`) {
			n++
		}
	}
	return n
}

func (m *checkedModel) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.got[len(m.got)-1]
}

// usageTap keeps the usage events on their way to the pipeline.
type usageTap struct {
	next   telemetry.Sink
	mu     sync.Mutex
	events []telemetry.Event
}

func (u *usageTap) Emit(e telemetry.Event) {
	u.mu.Lock()
	u.events = append(u.events, e)
	u.mu.Unlock()
	u.next.Emit(e)
}

// judged lists the usage events of judge calls.
func (u *usageTap) judged() (out []telemetry.Event) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, e := range u.events {
		if e.Tags[dataplane.TagSource] == dataplane.SourceGuardrail {
			out = append(out, e)
		}
	}
	return out
}

// surfaces are the three streaming relays: chat, native Messages and
// translated Responses.
var surfaces = []struct {
	name, path, model string
	body              func(model, prompt string, stream bool) obj
}{
	{"chat", "/v1/chat/completions", "llm/one", func(m, p string, s bool) obj {
		return obj{"model": m, "stream": s, "messages": list{obj{"role": "user", "content": p}}}
	}},
	{"messages", "/v1/messages", "ant/claude", func(m, p string, s bool) obj {
		return obj{"model": m, "stream": s, "max_tokens": 10000, "messages": list{obj{"role": "user", "content": p}}}
	}},
	{"responses", "/v1/responses", "llm/one", func(m, p string, s bool) obj {
		return obj{"model": m, "stream": s, "input": p}
	}},
}

// said is the reply text of a response, streamed or not.
func said(raw string) string {
	var out strings.Builder
	read := func(data string) {
		var d struct {
			Choices []struct{ Message, Delta struct{ Content string } }
			Content []struct{ Text string }
			Output  []struct{ Content []struct{ Text string } }
			Delta   json.RawMessage
			Type    string
		}
		if json.Unmarshal([]byte(data), &d) != nil {
			return
		}
		for _, c := range d.Choices {
			out.WriteString(c.Message.Content + c.Delta.Content)
		}
		for _, c := range d.Content {
			out.WriteString(c.Text)
		}
		for _, o := range d.Output {
			for _, c := range o.Content {
				out.WriteString(c.Text)
			}
		}
		var block struct{ Text string }
		var text string
		switch d.Type {
		case "content_block_delta":
			_ = json.Unmarshal(d.Delta, &block)
			out.WriteString(block.Text)
		case "response.output_text.delta":
			_ = json.Unmarshal(d.Delta, &text)
			out.WriteString(text)
		}
	}
	if !strings.Contains(raw, "data: ") {
		read(raw)
	}
	for _, line := range strings.Split(raw, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			read(data)
		}
	}
	return out.String()
}

// filtered reports whether a reply ended as a blocked one.
func filtered(raw string) bool {
	return strings.Contains(raw, "content_filter") || strings.Contains(raw, `"refusal"`)
}

// TestGuardrailChecks is the "done when" of WI-79, against a fake service and a
// fake provider.
func TestGuardrailChecks(t *testing.T) {
	model := &checkedModel{replies: map[string]string{}}
	llm := httptest.NewServer(model)
	t.Cleanup(llm.Close)
	svc := &checkService{calls: map[string]int{}, cancelled: make(chan struct{}, 4)}
	hooks := httptest.NewServer(svc)
	t.Cleanup(hooks.Close)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	ctx := t.Context()
	dbDir := t.TempDir()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(dbDir, "gw.db")})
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
	pipe := telemetry.New(st, telemetry.Options{})
	pipe.Start(context.Background())
	t.Cleanup(func() { _ = pipe.Shutdown(context.Background()) })
	usage := &usageTap{next: pipe}

	logs := &safeBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g := newGateway(testConfig("127.0.0.1:0", "127.0.0.1:0"), log,
		dataplane.Deps{Snapshots: mgr.Holder(), Providers: provider.Default(), Usage: usage, GuardrailHits: pipe, Logger: log},
		admin.Deps{Store: st, Cipher: cipher, Providers: provider.Default(), Hasher: hasher, Logger: log})
	must(t, g.start())
	t.Cleanup(func() { _ = g.shutdown(context.Background()) })

	var adminReplies strings.Builder
	var session string
	api := func(method, path string, body any, want int) obj {
		t.Helper()
		var in []byte
		if body != nil {
			in, _ = json.Marshal(body)
		}
		r, err := http.NewRequestWithContext(ctx, method, "http://"+g.adminAddr()+"/api/v1"+path, bytes.NewReader(in))
		must(t, err)
		r.Header.Set("Content-Type", "application/json")
		if session != "" {
			r.Header.Set("Authorization", "Bearer "+session)
		}
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if session != "" {
			adminReplies.Write(b)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, b, want)
		}
		out := obj{}
		_ = json.Unmarshal(b, &out)
		return out
	}
	session = api("POST", "/auth/login", obj{"email": "a@example.com", "password": testAdminPassword}, 200)["token"].(string)
	adminReplies.Reset()

	addModel := func(slug, kind, base string, names ...string) {
		t.Helper()
		id := api("POST", "/providers", obj{"slug": slug, "type": kind, "base_url": base}, 201)["id"].(string)
		if kind != "openai-compatible" {
			api("POST", "/providers/"+id+"/credentials", obj{"label": "k", "secret": "sk-ant-test"}, 201) //nolint:gosec // a made-up key
		}
		for _, name := range names {
			api("POST", "/models", obj{"provider_id": id, "name": name, "enabled": true,
				"pricing_override": obj{"input_per_mtok": 1, "output_per_mtok": 1}}, 201)
		}
	}
	addModel("llm", "openai-compatible", llm.URL+"/v1", "one", "judge")
	addModel("ant", "anthropic", llm.URL, "claude")
	addModel("oai", "openai", llm.URL+"/v1", "tts")

	type vkey struct{ id, plain string }
	newKey := func(name string) vkey {
		t.Helper()
		k := api("POST", "/keys", obj{"name": name, "expires_at": nil, "allowed_models": list{"*"},
			"rate_limits": obj{"rpm": 0, "tpm": 0}, "unlimited_budget": true}, 201)
		return vkey{k["id"].(string), k["key"].(string)}
	}
	// published waits until the snapshot holds the key with n guardrails on it.
	published := func(k vkey, n int) {
		t.Helper()
		waitFor(t, func() bool {
			snap := mgr.Holder().Current()
			got, ok := snap.KeyByID(k.id)
			return ok && len(snap.KeyGuardrails(got)) == n
		})
	}
	const secret = "Bearer SENTINEL-CREDENTIAL"
	webhook := func(over obj) obj {
		check := obj{"kind": "webhook", "on": "both", "mode": "act", "on_error": "block", "timeout_ms": 3000,
			"settings": obj{"url": hooks.URL + "/check", "header": "X-Check-Key"}}
		for k, v := range over {
			check[k] = v
		}
		return check
	}
	// guard sets up a switched-on check on the keys.
	guard := func(name string, check obj, keys ...vkey) string {
		t.Helper()
		targets := list{}
		for _, k := range keys {
			targets = append(targets, obj{"scope": "key", "scope_id": k.id})
		}
		body := obj{"name": name, "template": "custom", "check": check, "targets": targets}
		if check["kind"] == "webhook" {
			body["secrets"] = obj{"secret": secret}
		}
		id := api("POST", "/guardrails", body, 201)["id"].(string)
		api("PATCH", "/guardrails/"+id, obj{"enabled": true}, 200)
		return id
	}
	post := func(k vkey, path string, in obj) (int, string) {
		t.Helper()
		body, _ := json.Marshal(in)
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+g.dataAddr()+path, bytes.NewReader(body))
		must(t, err)
		r.Header.Set("Authorization", "Bearer "+k.plain)
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	send := func(k vkey, surface int, prompt string, stream bool) (int, string) {
		t.Helper()
		s := surfaces[surface]
		return post(k, s.path, s.body(s.model, prompt, stream))
	}

	acting, recording, holding := newKey("acting"), newKey("recording"), newKey("holding")
	actID := guard("act", webhook(nil), acting)
	recordID := guard("record", webhook(obj{"mode": "record"}), recording)
	guard("hold", webhook(obj{"on": "output", "hold": true}), holding)
	published(acting, 1)
	published(recording, 1)
	published(holding, 1)
	model.set("bad reply", "the reply is BAD indeed")
	model.set("swap reply", "the reply is SWAP indeed")

	t.Run("allow, block and replace on three surfaces", func(t *testing.T) {
		for i, s := range surfaces {
			for _, stream := range []bool{false, true} {
				where := fmt.Sprintf("%s stream=%v", s.name, stream)
				if code, raw := send(acting, i, "hello", stream); code != 200 || said(raw) != "fine" || filtered(raw) {
					t.Errorf("%s allow = %d %s", where, code, raw)
				}
				if code, raw := send(acting, i, "a BAD prompt", stream); code != 400 || !strings.Contains(raw, "blocked by a guardrail") {
					t.Errorf("%s blocked request = %d %s", where, code, raw)
				}
				if code, raw := send(acting, i, "SWAP this", stream); code != 200 || model.last() != "DONE this" {
					t.Errorf("%s replaced request = %d %s, provider got %q", where, code, raw, model.last())
				}
				code, raw := send(acting, i, "bad reply", stream)
				if code != 200 || !filtered(raw) || !stream && strings.Contains(said(raw), "BAD") {
					t.Errorf("%s blocked reply = %d %s", where, code, raw)
				}
				code, raw = send(acting, i, "swap reply", stream)
				// A reply on its way cannot be rewritten: a replacement ends it.
				if stream && (code != 200 || !filtered(raw)) || !stream && (code != 200 || said(raw) != "the reply is DONE indeed") {
					t.Errorf("%s replaced reply = %d %s", where, code, raw)
				}
				// Record only changes and stops nothing.
				for _, prompt := range []string{"bad reply", "swap reply"} {
					code, raw = send(recording, i, prompt, stream)
					if code != 200 || filtered(raw) || said(raw) != model.replies[prompt] {
						t.Errorf("%s record only, %s = %d %s", where, prompt, code, raw)
					}
				}
			}
			// Held: not a word goes out before the check.
			if code, raw := send(holding, i, "bad reply", true); code != 200 || said(raw) != "" || !filtered(raw) {
				t.Errorf("%s held = %d %s", s.name, code, raw)
			}
			if code, raw := send(holding, i, "swap reply", false); code != 200 || said(raw) != "the reply is DONE indeed" {
				t.Errorf("%s held, not streamed = %d %s", s.name, code, raw)
			}
		}
		must(t, pipe.Flush(ctx))
		for _, id := range []string{actID, recordID} {
			if hits := api("GET", "/guardrails/"+id, nil, 200)["hits_7d"].(float64); hits == 0 {
				t.Errorf("%s has no hits", id)
			}
		}
	})

	t.Run("an interim check ends a long stream early", func(t *testing.T) {
		long := "BAD " + strings.Repeat("word ", 4000)
		model.set("long", long)
		for i, s := range surfaces {
			code, raw := send(acting, i, "long", true)
			if got := said(raw); code != 200 || !filtered(raw) || len(got) >= len(long)*3/4 {
				t.Errorf("%s = %d, %d of %d characters, filtered=%v", s.name, code, len(got), len(long), filtered(raw))
			}
		}
	})

	t.Run("a slow or broken service follows the setting", func(t *testing.T) {
		model.set("junk", "JUNK")
		closed, open := newKey("fails-closed"), newKey("fails-open")
		broken := func(onError string) obj {
			return webhook(obj{"on_error": onError, "settings": obj{"url": gone.URL, "header": "X-Check-Key"}})
		}
		closedID := guard("broken-block", broken("block"), closed)
		guard("broken-allow", broken("allow"), open)
		published(closed, 1)
		published(open, 1)
		junkBlock, junkAllow := newKey("junk-block"), newKey("junk-allow")
		guard("junk-block", webhook(obj{"on": "output"}), junkBlock)
		guard("junk-allow", webhook(obj{"on": "output", "on_error": "allow"}), junkAllow)
		slow := newKey("slow")
		guard("slow", webhook(obj{"on": "input", "timeout_ms": 100}), slow)
		published(junkBlock, 1)
		published(junkAllow, 1)
		published(slow, 1)
		for i, s := range surfaces {
			if code, raw := send(closed, i, "hello", false); code != 502 || !strings.Contains(raw, "the request was not sent") {
				t.Errorf("%s unreachable, block = %d %s", s.name, code, raw)
			}
			if code, raw := send(open, i, "hello", false); code != 200 || said(raw) != "fine" {
				t.Errorf("%s unreachable, allow = %d %s", s.name, code, raw)
			}
			if code, raw := send(junkBlock, i, "junk", false); code != 502 || !strings.Contains(raw, "the reply was withheld") {
				t.Errorf("%s junk reply, block = %d %s", s.name, code, raw)
			}
			if code, raw := send(junkBlock, i, "junk", true); code != 200 || !filtered(raw) {
				t.Errorf("%s junk stream, block = %d %s", s.name, code, raw)
			}
			for _, stream := range []bool{false, true} {
				if code, raw := send(junkAllow, i, "junk", stream); code != 200 || said(raw) != "JUNK" || filtered(raw) {
					t.Errorf("%s junk reply, allow, stream=%v = %d %s", s.name, stream, code, raw)
				}
			}
			if code, raw := send(slow, i, "HANG", false); code != 502 {
				t.Errorf("%s slow = %d %s", s.name, code, raw)
			}
			<-svc.cancelled
		}
		must(t, pipe.Flush(ctx))
		days := api("GET", "/guardrails/"+closedID+"/hits", nil, 200)["data"].(list)
		if failed := days[len(days)-1].(obj)["failed"].(float64); failed != 3 {
			t.Errorf("failed = %v, want 3", failed)
		}
	})

	t.Run("the fixed rules run first", func(t *testing.T) {
		k := newKey("pii")
		id := api("POST", "/guardrails", obj{"name": "email", "template": "custom", "rules": list{obj{"type": "pii", "entities": list{"email"}, "action": "redact"}},
			"targets": list{obj{"scope": "key", "scope_id": k.id}}}, 201)["id"].(string)
		api("PATCH", "/guardrails/"+id, obj{"enabled": true}, 200)
		guard("after-rules", webhook(nil), k)
		published(k, 2)
		model.set("mail [REDACTED_EMAIL]", "write to reply@example.org")
		for _, stream := range []bool{false, true} {
			if code, raw := send(k, 0, "mail sentinel@example.org", stream); code != 200 {
				t.Errorf("stream=%v = %d %s", stream, code, raw)
			}
		}
		if seen := svc.received(); strings.Contains(seen, "@example.org") || !strings.Contains(seen, "REDACTED") {
			t.Errorf("service received %q", seen)
		}
	})

	t.Run("a key that keeps no data is skipped unless allowed", func(t *testing.T) {
		skipped, allowed := newKey("zr-skipped"), newKey("zr-allowed")
		for _, k := range []vkey{skipped, allowed} {
			api("PUT", "/keys/"+k.id+"/policy", obj{"allow": list{"*"}, "rate_limits": obj{"rpm": 0, "tpm": 0}, "unlimited_budget": true, "zero_retention": true}, 200)
		}
		guard("zr-skip", webhook(nil), skipped)
		guard("zr-allow", webhook(obj{"allow_zero_retention": true}), allowed)
		published(skipped, 1)
		published(allowed, 1)
		if code, raw := send(skipped, 0, "a BAD prompt", false); code != 200 || svc.count("zr-skip") != 0 {
			t.Errorf("skipped = %d %s, %d calls", code, raw, svc.count("zr-skip"))
		}
		if code, raw := send(allowed, 0, "a BAD prompt", false); code != 400 || svc.count("zr-allow") != 1 {
			t.Errorf("allowed = %d %s, %d calls", code, raw, svc.count("zr-allow"))
		}
	})

	t.Run("a client that leaves cancels its check", func(t *testing.T) {
		k := newKey("leaver")
		guard("leaver", webhook(obj{"on": "output", "timeout_ms": 30000, "on_error": "allow"}), k)
		published(k, 1)
		model.set("stay", "HANG "+strings.Repeat("word ", 400))
		body, _ := json.Marshal(surfaces[0].body("llm/one", "stay", true))
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		r, err := http.NewRequestWithContext(cctx, http.MethodPost, "http://"+g.dataAddr()+"/v1/chat/completions", bytes.NewReader(body))
		must(t, err)
		r.Header.Set("Authorization", "Bearer "+k.plain)
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		defer func() { _ = resp.Body.Close() }()
		waitFor(t, func() bool { return svc.count("leaver") == 1 })
		cancel()
		select {
		case <-svc.cancelled:
		case <-time.After(5 * time.Second):
			t.Fatal("the check outlived the client")
		}
		time.Sleep(100 * time.Millisecond)
		if got := svc.count("leaver"); got != 1 {
			t.Errorf("calls after the client left = %d, want 1", got)
		}
	})

	t.Run("an AI judge is paid once by its key and never judges itself", func(t *testing.T) {
		user, payer := newKey("judged"), newKey("payer")
		judge := func(key vkey) obj {
			return obj{"kind": "judge", "on": "both", "mode": "act", "on_error": "block", "timeout_ms": 5000,
				"settings": obj{"rule": "Block the word BAD.", "model": "llm/judge", "key_id": key.id}}
		}
		// The payer carries the same guardrail: no loop.
		guard("judge", judge(payer), user, payer)
		published(user, 1)
		published(payer, 1)
		before := len(usage.judged())
		if code, raw := send(user, 0, "hello", false); code != 200 || said(raw) != "fine" {
			t.Fatalf("allow = %d %s", code, raw)
		}
		events := usage.judged()[before:]
		if len(events) != 2 { // the request and the reply
			t.Fatalf("judge calls = %d, want 2", len(events))
		}
		for _, e := range events {
			if e.KeyID != payer.id || e.Status != 200 || e.CostNanoUSD <= 0 {
				t.Errorf("judge usage = key %s status %d cost %d", e.KeyID, e.Status, e.CostNanoUSD)
			}
		}
		if code, raw := send(user, 0, "a BAD prompt", false); code != 400 {
			t.Errorf("block = %d %s", code, raw)
		}
		if code, raw := send(payer, 0, "a BAD prompt", false); code != 400 || len(usage.judged()) != before+4 {
			t.Errorf("the payer's own request = %d %s, judge calls %d", code, raw, len(usage.judged())-before)
		}

		// A job is judged when it runs, not when it is submitted or replayed.
		before = len(usage.judged())
		body, _ := json.Marshal(surfaces[0].body("llm/one", "hello", false))
		job := dataplane.JobRequest{Endpoint: "/v1/chat/completions", KeyID: user.id, TraceID: "job-1", Header: http.Header{}, Body: body}
		for _, replay := range []bool{false, true} {
			job.Replay = replay
			held, err := g.dp.ReserveJob(ctx, httptest.NewRecorder(), job)
			if err != nil || held == nil {
				t.Fatalf("reserve = %v, %v", held, err)
			}
			held.Release()
		}
		job.Replay = false
		if n := len(usage.judged()) - before; n != 0 {
			t.Errorf("judge calls before the run = %d", n)
		}
		out := httptest.NewRecorder()
		if _, err := g.dp.RunJob(ctx, out, job); err != nil || out.Code != 200 {
			t.Fatalf("run = %d %s, %v", out.Code, out.Body, err)
		}
		if n := len(usage.judged()) - before; n != 2 {
			t.Errorf("judge calls of one run = %d, want 2", n)
		}

		// A payer over its budget cannot be used: the check fails.
		api("PUT", "/keys/"+payer.id+"/budgets/total", obj{"limit_usd": 0}, 200)
		waitFor(t, func() bool { code, _ := send(user, 0, "hello", false); return code == 502 })
		last := usage.judged()
		if e := last[len(last)-1]; e.KeyID != payer.id || e.Status == 200 || !e.LimitRejected {
			t.Errorf("over budget = status %d, limit rejected %v", e.Status, e.LimitRejected)
		}
		if !strings.Contains(logs.String(), `"reason":"answered with HTTP `) {
			t.Error("the refusal is not logged as the reason")
		}
	})

	t.Run("tool calls are checked both ways", func(t *testing.T) {
		use, err := g.dp.BeginTool(acting.id, "")
		must(t, err)
		defer use.Done()
		for name, check := range map[string]func(context.Context, json.RawMessage) (json.RawMessage, error){"arguments": use.Arguments, "result": use.Result} {
			if got, err := check(ctx, json.RawMessage(`{"q":"hello"}`)); err != nil || string(got) != `{"q":"hello"}` {
				t.Errorf("%s allow = %s, %v", name, got, err)
			}
			if _, err := check(ctx, json.RawMessage(`{"q":"BAD"}`)); !errors.Is(err, dataplane.ErrToolBlocked) {
				t.Errorf("%s block = %v", name, err)
			}
			if got, err := check(ctx, json.RawMessage(`{"q":"SWAP it"}`)); err != nil || string(got) != `{"q":"DONE it"}` {
				t.Errorf("%s replace = %s, %v", name, got, err)
			}
		}
	})

	t.Run("a judge's calls are neither cached nor stored", func(t *testing.T) {
		config := api("POST", "/configs", obj{"name": "judge-cached", "body": obj{"model": "llm/judge",
			"cache": obj{"mode": "simple", "ttl_s": 600}}}, 201)["id"].(string)
		api("POST", "/aliases", obj{"name": "judge-cached", "config_id": config}, 201)
		user, payer := newKey("cache-judged"), newKey("cache-payer")
		api("PUT", "/keys/"+payer.id+"/policy", obj{"allow": list{"*"}, "rate_limits": obj{"rpm": 0, "tpm": 0}, "unlimited_budget": true, "tracing": true}, 200)
		guard("judge-cached", obj{"kind": "judge", "on": "input", "mode": "act", "on_error": "block", "timeout_ms": 5000,
			"settings": obj{"rule": "Block the word BAD.", "model": "judge-cached", "key_id": payer.id}}, user)
		published(user, 1)

		// The payer's own requests are cached and traced.
		ask := func(k vkey, prompt string) {
			t.Helper()
			if code, raw := post(k, "/v1/chat/completions", surfaces[0].body("judge-cached", prompt, false)); code != 200 {
				t.Fatalf("%s = %d %s", prompt, code, raw)
			}
		}
		waitFor(t, func() bool {
			code, _ := post(payer, "/v1/chat/completions", surfaces[0].body("judge-cached", "warm", false))
			return code == 200
		})
		before := model.asked()
		direct := `{"direction":"request","texts":["control"]}`
		ask(payer, direct)
		ask(payer, direct)
		if n := model.asked() - before; n != 1 {
			t.Fatalf("calls for the payer's own repeated request = %d, want 1 (cached)", n)
		}
		usage.mu.Lock()
		traced := usage.events[len(usage.events)-1].Trace != nil
		usage.mu.Unlock()
		if !traced {
			t.Fatal("the payer is not traced")
		}

		before, judged := model.asked(), len(usage.judged())
		ask(user, "same words")
		ask(user, "same words")
		if n := model.asked() - before; n != 2 {
			t.Errorf("judge calls to the provider = %d, want 2", n)
		}
		for _, e := range usage.judged()[judged:] {
			if e.Trace != nil {
				t.Errorf("a judge call kept a trace: %s", e.Trace.Request)
			}
		}
	})

	t.Run("embeddings, speech and the playground are checked", func(t *testing.T) {
		closed, open := newKey("other-closed"), newKey("other-open")
		guard("other-block", webhook(nil), closed)
		guard("other-allow", webhook(obj{"on_error": "allow"}), open)
		published(closed, 1)
		published(open, 1)
		embed := func(k vkey, input any) (int, string) {
			t.Helper()
			return post(k, "/v1/embeddings", obj{"model": "llm/one", "input": input})
		}
		if code, raw := embed(closed, "fine"); code != 200 {
			t.Errorf("embeddings allow = %d %s", code, raw)
		}
		if code, raw := embed(closed, "a BAD one"); code != 400 || !strings.Contains(raw, "content_blocked") {
			t.Errorf("embeddings block = %d %s", code, raw)
		}
		// Token ids cannot be read: the setting decides, and nothing is sent.
		calls := svc.count("other-block") + svc.count("other-allow")
		if code, raw := embed(closed, list{1, 2, 3}); code != 502 || !strings.Contains(raw, "guardrail_failed") {
			t.Errorf("token ids, block = %d %s", code, raw)
		}
		if code, raw := embed(open, list{1, 2, 3}); code != 200 {
			t.Errorf("token ids, allow = %d %s", code, raw)
		}
		if n := svc.count("other-block") + svc.count("other-allow"); n != calls {
			t.Errorf("unreadable input was sent %d times", n-calls)
		}

		speak := func(k vkey, text string) (int, string) {
			t.Helper()
			return post(k, "/v1/audio/speech", obj{"model": "oai/tts", "input": text, "voice": "alloy"})
		}
		if code, raw := speak(closed, "hello"); code != 200 || raw != "SOUND" {
			t.Errorf("speech allow = %d %s", code, raw)
		}
		if code, raw := speak(closed, "a BAD line"); code != 400 || !strings.Contains(raw, "content_blocked") {
			t.Errorf("speech block = %d %s", code, raw)
		}
		if code, raw := speak(closed, "JUNK"); code != 502 {
			t.Errorf("speech, junk, block = %d %s", code, raw)
		}
		if code, raw := speak(open, "JUNK"); code != 200 || raw != "SOUND" {
			t.Errorf("speech, junk, allow = %d %s", code, raw)
		}

		k, ok := mgr.Holder().Current().KeyByID(closed.id)
		if !ok {
			t.Fatal("key gone")
		}
		for prompt, want := range map[string]int{"hello": 200, "a BAD prompt": 400} {
			var chat canonical.ChatRequest
			must(t, json.Unmarshal([]byte(`{"model":"llm/one","messages":[{"role":"user","content":"`+prompt+`"}]}`), &chat))
			out := httptest.NewRecorder()
			_, err := g.dp.RunPlayground(ctx, out, dataplane.PlaygroundRequest{OrgID: k.OrgID, UserID: "admin", KeyID: closed.id, Chat: &chat, TraceID: "play"})
			if err != nil || out.Code != want {
				t.Errorf("playground %q = %d %s, %v", prompt, out.Code, out.Body, err)
			}
		}
	})

	t.Run("a record-only check that is down lets requests through", func(t *testing.T) {
		k := newKey("record-down")
		id := guard("record-down", webhook(obj{"mode": "record", "on_error": "block", "settings": obj{"url": gone.URL, "header": "X-Check-Key"}}), k)
		published(k, 1)
		for i, s := range surfaces {
			for _, stream := range []bool{false, true} {
				if code, raw := send(k, i, "hello", stream); code != 200 || said(raw) != "fine" || filtered(raw) {
					t.Errorf("%s stream=%v = %d %s", s.name, stream, code, raw)
				}
			}
		}
		must(t, pipe.Flush(ctx))
		days := api("GET", "/guardrails/"+id+"/hits", nil, 200)["data"].(list)
		// Six requests, each failing on the way in and on the way out.
		if failed := days[len(days)-1].(obj)["failed"].(float64); failed != 12 {
			t.Errorf("failed = %v, want 12", failed)
		}
	})

	t.Run("secrets that cannot be read are asked for again", func(t *testing.T) {
		rows, err := st.ListGuardrails(ctx)
		must(t, err)
		for _, row := range rows {
			if row.ID != actID {
				continue
			}
			good := row.Secret
			row.Secret = "unreadable"
			row, err = st.UpdateGuardrail(ctx, row)
			must(t, err)
			api("PATCH", "/guardrails/"+actID, obj{"check": webhook(nil), "secrets": obj{}}, 400)
			api("PATCH", "/guardrails/"+actID, obj{"check": webhook(nil)}, 400)
			if now, err := st.GetGuardrail(ctx, actID); err != nil || now.Secret != "unreadable" {
				t.Errorf("secrets after a refused edit = %q, %v", now.Secret, err)
			}
			row.Secret = good
			_, err = st.UpdateGuardrail(ctx, row)
			must(t, err)
		}
	})

	// WI-80: an outside service works through the same stage; Presidio's
	// published shape stands for the analyzer.
	t.Run("presidio hides personal data before the model sees it", func(t *testing.T) {
		analyzer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct{ Text []string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			found := make([]list, len(req.Text))
			for i, text := range req.Text {
				found[i] = list{}
				if at := strings.Index(text, "jane@example.com"); at >= 0 && r.URL.Path == "/analyze" {
					found[i] = list{obj{"entity_type": "EMAIL_ADDRESS", "start": at, "end": at + 16, "score": 1}}
				}
			}
			_ = json.NewEncoder(w).Encode(found)
		}))
		t.Cleanup(analyzer.Close)
		private := newKey("private")
		guard("pii", obj{"kind": "presidio", "on": "input", "mode": "act", "on_error": "block", "timeout_ms": 3000,
			"settings": obj{"analyzer_url": analyzer.URL}}, private)
		published(private, 1)
		if code, raw := send(private, 0, "mail jane@example.com now", false); code != 200 || model.last() != "mail <EMAIL_ADDRESS> now" {
			t.Errorf("presidio = %d %s, provider got %q", code, raw, model.last())
		}
	})

	t.Run("addresses and secrets", func(t *testing.T) {
		private := webhook(obj{"settings": obj{"url": "https://10.1.2.3/check"}})
		api("POST", "/guardrails", obj{"name": "private", "template": "custom", "check": private}, 400)
		api("POST", "/guardrails/try", obj{"check": private, "direction": "input", "text": "x"}, 400)
		api("PATCH", "/guardrails/"+actID, obj{"check": private, "secrets": obj{"secret": secret}}, 400)
		// A new address needs the secrets again; a rule list never replaces a check.
		moved := webhook(obj{"settings": obj{"url": hooks.URL + "/elsewhere", "header": "X-Check-Key"}})
		api("PATCH", "/guardrails/"+actID, obj{"check": moved}, 400)
		api("PATCH", "/guardrails/"+actID, obj{"rules": list{obj{"type": "secrets", "action": "audit"}}}, 400)
		api("PATCH", "/guardrails/"+actID, obj{"check": moved, "secrets": obj{"secret": secret}}, 200)
		// Unchanged address: the stored secret is kept, and used by a try.
		got := api("PATCH", "/guardrails/"+actID, obj{"check": moved}, 200)
		if fmt.Sprint(got["secrets_set"]) != "[secret]" || got["receiver"] != strings.TrimPrefix(hooks.URL, "http://") {
			t.Errorf("stored = %v", got)
		}
		svc.mu.Lock()
		svc.credentials = nil
		svc.mu.Unlock()
		tried := api("POST", "/guardrails/try", obj{"check": moved, "guardrail_id": actID, "direction": "input", "text": "SWAP SENTINEL-TRIED"}, 200)
		if tried["verdict"] != "hidden" || tried["text"] != "DONE SENTINEL-TRIED" {
			t.Errorf("try = %v", tried)
		}
		if failed := api("POST", "/guardrails/try", obj{"check": moved, "guardrail_id": actID, "direction": "input", "text": "JUNK"}, 200); failed["verdict"] != "failed" || failed["reason"] == "" {
			t.Errorf("failed try = %v", failed)
		}
		svc.mu.Lock()
		sent := strings.Join(svc.credentials, ",")
		svc.mu.Unlock()
		if sent != secret+","+secret {
			t.Errorf("credential sent = %q", sent)
		}
		api("GET", "/guardrails", nil, 200)
		api("GET", "/audit", nil, 200)
		must(t, pipe.Flush(ctx))

		stored := &bytes.Buffer{}
		files, err := filepath.Glob(filepath.Join(dbDir, "gw.db*"))
		must(t, err)
		for _, f := range files {
			b, err := os.ReadFile(f) //nolint:gosec // the test's own database
			must(t, err)
			stored.Write(b)
		}
		for where, text := range map[string]string{"admin replies": adminReplies.String(), "logs": logs.String(), "database": stored.String()} {
			for _, never := range []string{"SENTINEL-CREDENTIAL", "SENTINEL-TRIED", "SERVICEWORDS", "sentinel@example.org"} {
				// The try's own answer is the one place its text comes back.
				if where == "admin replies" && never == "SENTINEL-TRIED" {
					continue
				}
				if strings.Contains(text, never) {
					t.Errorf("%s hold %s", where, never)
				}
			}
		}

		// The secrets move to a new master key with everything else.
		next, err := secrets.ParseMasterKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)))
		must(t, err)
		rotated, err := secrets.NewCipher(next, mk)
		must(t, err)
		changed, _, err := reencryptCredentials(ctx, st, rotated)
		must(t, err)
		rows, err := st.ListGuardrails(ctx)
		must(t, err)
		sealed := 0
		for _, g := range rows {
			if g.Secret == "" {
				continue
			}
			sealed++
			if v, err := secrets.CiphertextKeyVersion(g.Secret); err != nil || v != rotated.KeyVersion() {
				t.Errorf("guardrail %s sealed under %d, %v", g.Name, v, err)
			}
		}
		if sealed == 0 || changed < sealed {
			t.Errorf("re-encrypted %d, sealed guardrails %d", changed, sealed)
		}
	})
}
