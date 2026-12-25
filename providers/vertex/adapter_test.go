package vertex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/gemini"
)

const (
	claudeOK = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}`

	claudeSSE = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-test\",\"content\":[],\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	geminiSSE = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hel\"}]},\"index\":0}]}\r\n\r\n" +
		"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"lo\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":2,\"totalTokenCount\":6}}\r\n\r\n"
)

func TestGeminiChatAndStream(t *testing.T) {
	up := newUpstream(t, jsonReply(200, geminiOK))
	r := newRig(t, modeKey, testSettings, up)
	req := userReq("gemini-test")
	resp, err := r.a.Chat(t.Context(), req)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if got := resp.Choices[0].Message.Content.Text(); got != "hi" {
		t.Errorf("text = %q", got)
	}
	if resp.Usage == nil || resp.Usage.TotalTokens != 4 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	got := up.requests()[0]
	if got.Path != "/v1/projects/"+testProject+"/locations/"+testRegion+"/publishers/google/models/gemini-test:generateContent" {
		t.Errorf("path = %q", got.Path)
	}
	want, _ := gemini.BuildRequest(req)
	if !bytes.Equal(got.Body, want) {
		t.Errorf("body differs from gemini.BuildRequest:\n got %s\nwant %s", got.Body, want)
	}
	if got.Header.Get("Authorization") != "Bearer "+fakeAccessTok+"-1" || got.Header.Get("X-Goog-Api-Key") != "" {
		t.Errorf("auth headers = %v", got.Header)
	}

	up.set(sseReply(geminiSSE))
	s, err := r.a.ChatStream(t.Context(), userReq("gemini-test"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	defer func() { _ = s.Close() }()
	out, err := canonical.Collect(t.Context(), s)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if out.Choices[0].Message.Content.Text() != "hello" || out.Usage == nil || out.Usage.TotalTokens != 6 {
		t.Errorf("stream result = %+v", out)
	}
	sreq := up.requests()[1]
	if sreq.Query != "alt=sse" || !strings.HasSuffix(sreq.Path, ":streamGenerateContent") {
		t.Errorf("stream request = %s ?%s", sreq.Path, sreq.Query)
	}
	if sreq.Header.Get("Accept") != "text/event-stream" {
		t.Errorf("Accept = %q", sreq.Header.Get("Accept"))
	}

	// A first-frame error object is returned from ChatStream itself.
	up.set(sseReply("data: {\"error\":{\"code\":429,\"message\":\"slow down\",\"status\":\"RESOURCE_EXHAUSTED\"}}\r\n\r\n"))
	_, err = r.a.ChatStream(t.Context(), userReq("gemini-test"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindQuota {
		t.Fatalf("first-frame err = %v, want quota", err)
	}
}

func TestClaudeRequestBody(t *testing.T) {
	up := newUpstream(t, jsonReply(200, claudeOK))
	r := newRig(t, modeKey, testSettings, up)
	if _, err := r.a.Chat(t.Context(), userReq("claude-test")); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(up.requests()[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["model"]; ok {
		t.Error("model must not be in a rawPredict body")
	}
	if string(body["anthropic_version"]) != `"vertex-2023-10-16"` {
		t.Errorf("anthropic_version = %s", body["anthropic_version"])
	}
	if _, ok := body["stream"]; ok {
		t.Errorf("stream present on the non-streaming path: %s", body["stream"])
	}
	if !strings.HasSuffix(up.requests()[0].Path, "/publishers/anthropic/models/claude-test:rawPredict") {
		t.Errorf("path = %q", up.requests()[0].Path)
	}

	up.set(sseReply(claudeSSE))
	s, err := r.a.ChatStream(t.Context(), userReq("claude-test"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	_ = s.Close()
	sreq := up.requests()[1]
	body = nil
	_ = json.Unmarshal(sreq.Body, &body)
	if string(body["stream"]) != "true" || !strings.HasSuffix(sreq.Path, ":streamRawPredict") {
		t.Errorf("stream request path=%q stream=%s", sreq.Path, body["stream"])
	}

	two := 2
	bad := userReq("claude-test")
	bad.N = &two
	rf := userReq("claude-test")
	rf.ResponseFormat = json.RawMessage(`{"type":"json_object"}`)
	for name, q := range map[string]*canonical.ChatRequest{"n2": bad, "response_format": rf} {
		_, err := r.a.Chat(t.Context(), q)
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest {
			t.Errorf("%s: err = %v, want bad_request", name, err)
		}
	}
	if len(up.requests()) != 2 {
		t.Errorf("rejected requests reached upstream: %d requests", len(up.requests()))
	}
}

func TestClaudeChatAndStream(t *testing.T) {
	up := newUpstream(t, jsonReply(200, claudeOK))
	r := newRig(t, modeADC, testSettings, up)
	resp, err := r.a.Chat(t.Context(), userReq("claude-test"))
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Choices[0].Message.Content.Text() != "hi" {
		t.Errorf("text = %q", resp.Choices[0].Message.Content.Text())
	}
	if u := resp.Usage; u == nil || u.CachedTokens != 3 || u.CacheCreationTokens != 4 || u.CompletionTokens != 2 {
		t.Errorf("usage = %+v, want cache counters folded", u)
	}

	up.set(jsonReply(200, `{"id":"m","type":"message","role":"assistant","model":"c","content":[{"type":"thinking","thinking":"hmm","signature":"sig1"},{"type":"tool_use","id":"tu_1","name":"get_weather","input":{"city":"Paris"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`))
	resp, err = r.a.Chat(t.Context(), userReq("claude-test"))
	if err != nil {
		t.Fatalf("Chat tools: %v", err)
	}
	calls := resp.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Name != "get_weather" || !json.Valid([]byte(calls[0].Function.Arguments)) {
		t.Errorf("tool calls = %+v", calls)
	}
	if rb := resp.Choices[0].Message.Reasoning; len(rb) != 1 || rb[0].Signature != "sig1" {
		t.Errorf("reasoning = %+v", rb)
	}

	up.set(sseReply(claudeSSE))
	s, err := r.a.ChatStream(t.Context(), userReq("claude-test"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	defer func() { _ = s.Close() }()
	out, err := canonical.Collect(t.Context(), s)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if out.Choices[0].Message.Content.Text() != "hello" {
		t.Errorf("stream text = %q", out.Choices[0].Message.Content.Text())
	}

	up.set(sseReply("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"))
	_, err = r.a.ChatStream(t.Context(), userReq("claude-test"))
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable {
		t.Fatalf("first-frame err = %v, want retryable", err)
	}
}

func TestChatDoesNotMutateRequest(t *testing.T) {
	for _, model := range []string{"gemini-test", "claude-test"} {
		up := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "anthropic") {
				jsonReply(200, claudeOK)(w, r)
				return
			}
			jsonReply(200, geminiOK)(w, r)
		})
		r := newRig(t, modeADC, testSettings, up)
		temp := 0.5
		req := userReq(model)
		req.Temperature = &temp
		req.Messages = append([]canonical.Message{{Role: canonical.RoleSystem, Content: canonical.TextContent("Be brief.")}}, req.Messages...)
		before, _ := json.Marshal(req)
		snapshot := *req
		if _, err := r.a.Chat(t.Context(), req); err != nil {
			t.Fatalf("%s Chat: %v", model, err)
		}
		after, _ := json.Marshal(req)
		if !bytes.Equal(before, after) || !reflect.DeepEqual(snapshot.Messages, req.Messages) {
			t.Errorf("%s: request mutated:\n before %s\n after  %s", model, before, after)
		}
	}
}

func TestMapError(t *testing.T) {
	const retry = "7"
	cases := []struct {
		name   string
		status int
		body   string
		kind   gwerr.Kind
	}{
		{"google_400", 400, `{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`, gwerr.KindBadRequest},
		{"google_401", 401, `{"error":{"code":401,"message":"no","status":"UNAUTHENTICATED"}}`, gwerr.KindAuth},
		{"google_403", 403, `{"error":{"code":403,"message":"no","status":"PERMISSION_DENIED"}}`, gwerr.KindAuth},
		{"google_404", 404, `{"error":{"code":404,"message":"no model","status":"NOT_FOUND"}}`, gwerr.KindBadRequest},
		{"google_429", 429, `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`, gwerr.KindQuota},
		{"google_500", 500, `{"error":{"code":500,"message":"oops","status":"INTERNAL"}}`, gwerr.KindRetryable},
		{"google_503", 503, `{"error":{"code":503,"message":"down","status":"UNAVAILABLE"}}`, gwerr.KindRetryable},
		{"anthropic_429", 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, gwerr.KindQuota},
		{"html_502", 502, `<html>Bad gateway for projects/zw-test-project</html>`, gwerr.KindRetryable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", retry)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			r := newRig(t, modeADC, testSettings, up)
			_, err := r.a.Chat(t.Context(), userReq("gemini-test"))
			var ge *gwerr.Error
			if !errors.As(err, &ge) {
				t.Fatalf("err = %v, want *gwerr.Error", err)
			}
			if ge.Kind != tc.kind {
				t.Errorf("kind = %q, want %q", ge.Kind, tc.kind)
			}
			if tc.status == 429 || tc.status >= 500 {
				if ge.RetryAfter.Seconds() != 7 {
					t.Errorf("RetryAfter = %v, want 7s", ge.RetryAfter)
				}
			}
			for _, leak := range []string{up.srv.URL, testProject, "/publishers/"} {
				if strings.Contains(ge.Error(), leak) {
					t.Errorf("error text %q leaks %q", ge.Error(), leak)
				}
			}
			if tc.name == "html_502" && !strings.Contains(ge.Message, unparseableMessage) {
				t.Errorf("message = %q, want the fixed unparseable message", ge.Message)
			}
		})
	}
}

// capture is a slog handler that keeps every record it sees as text.
type capture struct {
	mu  *sync.Mutex
	buf *strings.Builder
}

func (c capture) Enabled(context.Context, slog.Level) bool { return true }
func (c capture) Handle(_ context.Context, rec slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.WriteString(rec.Message)
	rec.Attrs(func(a slog.Attr) bool {
		c.buf.WriteString(" " + a.Key + "=" + a.Value.Resolve().String())
		return true
	})
	c.buf.WriteString("\n")
	return nil
}
func (c capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c capture) WithGroup(string) slog.Handler      { return c }

func TestNoSecretInLogs(t *testing.T) {
	var mu sync.Mutex
	var buf strings.Builder
	logger := slog.New(capture{mu: &mu, buf: &buf})
	up := newUpstream(t, jsonReply(200, geminiOK))
	for _, mode := range []struct{ id, set string }{{modeKey, testSettings}, {modeADC, testSettings}, {modeImpersonation, impersonateSet}} {
		r := newRig(t, mode.id, mode.set, up)
		cfg := provider.Config{Slug: "log-test", AuthMode: mode.id, BaseURL: up.srv.URL, Settings: json.RawMessage(mode.set), Logger: logger}
		if err := r.a.Init(cfg, r.pool); err != nil {
			t.Fatal(err)
		}
		_, _ = r.a.Chat(t.Context(), userReq("gemini-test"))
		up.set(jsonReply(403, `{"error":{"code":403,"message":"denied","status":"PERMISSION_DENIED"}}`))
		_, _ = r.a.Chat(t.Context(), userReq("gemini-test"))
		up.set(jsonReply(200, geminiOK))
		_, _ = testConnection(t, r.a)
		r.g.tokenStatus, r.g.iamStatus = 500, 500
		r.a.res.invalidate(provider.Credential{ID: "cred-1"})
		_, _ = r.a.Chat(t.Context(), userReq("gemini-test"))
		_ = keyBlobFormats()
	}
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	for _, secret := range []string{"PRIVATE KEY", keyID, fakeAccessTok, fakeADCToken, fakeImpersTok, testProject, "Say hi."} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %q:\n%s", secret, logs)
		}
	}
}

// keyBlobFormats formats a keyBlob every way and returns the text, which must
// be redacted.
func keyBlobFormats() string {
	b, _ := parseKey(keyJSON(), "")
	return strings.Join([]string{b.String(), b.GoString(), b.LogValue().String()}, "|")
}

func TestKeyBlobRedacts(t *testing.T) {
	out := keyBlobFormats()
	if strings.Count(out, redacted) != 3 || strings.Contains(out, "PRIVATE KEY") {
		t.Errorf("keyBlob formats = %q", out)
	}
}

func TestListModelsNotSupported(t *testing.T) {
	r := newRig(t, modeADC, testSettings, nil)
	if _, err := r.a.ListModels(t.Context()); !errors.Is(err, provider.ErrNotSupported) {
		t.Errorf("ListModels err = %v, want ErrNotSupported", err)
	}
}
