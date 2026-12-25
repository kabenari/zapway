package vertex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// messagesBody holds a thinking signature, cache_control and a server tool, none
// of which may change on the way through.
const messagesBody = `{"model":"ignored-by-vertex","max_tokens":64,"system":[{"type":"text","text":"Be brief.","cache_control":{"type":"ephemeral"}}],` +
	`"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":2}],` +
	`"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"c2lnbmF0dXJl=="}]},{"role":"user","content":"Hi"}],"thinking":{"type":"enabled","budget_tokens":1024}}`

func mustFields(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("body is not a JSON object: %v: %s", err, b)
	}
	return m
}

func TestMessagesBodyRewrite(t *testing.T) {
	up := newUpstream(t, jsonReply(200, claudeOK))
	r := newRig(t, modeADC, testSettings, up)
	hdr := http.Header{}
	hdr.Set("anthropic-beta", "prompt-caching-2024-07-31")
	hdr.Set("Authorization", "Bearer client-secret")
	hdr.Set("X-Api-Key", "client-key")
	hdr.Set("x-gw-anything", "x")
	res, err := r.a.Messages(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(messagesBody), Header: hdr})
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if res.Usage == nil || res.Usage.CachedTokens != 3 || res.Usage.CompletionTokens != 2 {
		t.Errorf("usage = %+v", res.Usage)
	}
	if !bytes.Equal(res.Body, []byte(claudeOK)) {
		t.Errorf("response body changed: %s", res.Body)
	}
	got := up.requests()[0]
	in, out := mustFields(t, []byte(messagesBody)), mustFields(t, got.Body)
	if _, ok := out["model"]; ok {
		t.Error("model not removed")
	}
	if string(out["anthropic_version"]) != `"vertex-2023-10-16"` {
		t.Errorf("anthropic_version = %s", out["anthropic_version"])
	}
	for k, v := range in {
		if k == "model" {
			continue
		}
		if !bytes.Equal(out[k], v) {
			t.Errorf("field %q changed:\n got %s\nwant %s", k, out[k], v)
		}
	}
	if len(out) != len(in) { // -model +anthropic_version
		t.Errorf("fields in=%d out=%d", len(in), len(out))
	}
	if !strings.HasSuffix(got.Path, "/publishers/anthropic/models/claude-test:rawPredict") {
		t.Errorf("path = %q", got.Path)
	}
	if got.Header.Get("Anthropic-Beta") != "prompt-caching-2024-07-31" {
		t.Errorf("anthropic-beta = %q", got.Header.Get("Anthropic-Beta"))
	}
	if got.Header.Get("Authorization") != "Bearer "+fakeADCToken {
		t.Errorf("Authorization = %q, want the gateway token", got.Header.Get("Authorization"))
	}
	for _, h := range []string{"X-Api-Key", "X-Gw-Anything"} {
		if got.Header.Get(h) != "" {
			t.Errorf("client header %s was forwarded", h)
		}
	}

	// An existing anthropic_version is kept.
	b := `{"anthropic_version":"vertex-2023-10-16","max_tokens":1,"messages":[]}`
	if _, err := r.a.Messages(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(b)}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.Messages(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(`[1]`)}); err == nil {
		t.Error("a non-object body was accepted")
	}
}

func readAll(t *testing.T, s provider.NativeStream) ([]byte, error) {
	t.Helper()
	b, err := io.ReadAll(s)
	return b, err
}

func TestMessagesStreamPassesThroughAndCountsUsage(t *testing.T) {
	up := newUpstream(t, sseReply(claudeSSE))
	r := newRig(t, modeKey, testSettings, up)
	body := strings.Replace(messagesBody, `"max_tokens":64,`, `"max_tokens":64,"stream":true,`, 1)
	s, err := r.a.MessagesStream(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(body)})
	if err != nil {
		t.Fatalf("MessagesStream: %v", err)
	}
	defer func() { _ = s.Close() }()
	got, err := readAll(t, s)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != claudeSSE {
		t.Errorf("stream bytes differ:\n got %q\nwant %q", got, claudeSSE)
	}
	u := s.Usage()
	if u == nil || u.PromptTokens != 7 || u.CompletionTokens != 9 {
		t.Errorf("usage = %+v, want prompt 7 completion 9", u)
	}
	req := up.requests()[0]
	if !strings.HasSuffix(req.Path, ":streamRawPredict") || string(mustFields(t, req.Body)["stream"]) != "true" {
		t.Errorf("request = %s stream=%s", req.Path, mustFields(t, req.Body)["stream"])
	}
	if req.Header.Get("Accept") != "text/event-stream" {
		t.Errorf("Accept = %q", req.Header.Get("Accept"))
	}
}

func TestMessagesStreamErrors(t *testing.T) {
	t.Run("status_error_returned_from_open", func(t *testing.T) {
		up := newUpstream(t, jsonReply(429, `{"error":{"code":429,"message":"q","status":"RESOURCE_EXHAUSTED"}}`))
		r := newRig(t, modeADC, testSettings, up)
		_, err := r.a.MessagesStream(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(messagesBody)})
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindQuota {
			t.Fatalf("err = %v, want quota", err)
		}
	})
	t.Run("first_frame_error_returned_from_open", func(t *testing.T) {
		up := newUpstream(t, sseReply("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"))
		r := newRig(t, modeADC, testSettings, up)
		_, err := r.a.MessagesStream(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(messagesBody)})
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable {
			t.Fatalf("err = %v, want retryable", err)
		}
	})
	t.Run("truncated_stream_ends_with_one_error_frame", func(t *testing.T) {
		cut := claudeSSE[:strings.Index(claudeSSE, "event: message_delta")]
		up := newUpstream(t, sseReply(cut))
		r := newRig(t, modeADC, testSettings, up)
		s, err := r.a.MessagesStream(t.Context(), &provider.NativeRequest{Model: "claude-test", Body: []byte(messagesBody)})
		if err != nil {
			t.Fatalf("MessagesStream: %v", err)
		}
		defer func() { _ = s.Close() }()
		got, err := readAll(t, s)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !strings.HasPrefix(string(got), cut) {
			t.Error("upstream bytes were not passed through first")
		}
		tail := strings.TrimPrefix(string(got), cut)
		if strings.Count(tail, "event: error") != 1 || !strings.HasSuffix(tail, "\n\n") {
			t.Errorf("tail = %q, want exactly one error frame", tail)
		}
		var ev struct{ Type string }
		data := strings.TrimSpace(strings.TrimPrefix(strings.SplitN(tail, "\n", 3)[1], "data:"))
		if err := json.Unmarshal([]byte(data), &ev); err != nil || ev.Type != "error" {
			t.Errorf("error frame data = %q (%v)", data, err)
		}
		if u := s.Usage(); u == nil || u.PromptTokens != 7 {
			t.Errorf("usage after truncation = %+v", u)
		}
	})
}

func TestMessagesRejectsGeminiModel(t *testing.T) {
	up := newUpstream(t, jsonReply(200, claudeOK))
	r := newRig(t, modeADC, testSettings, up)
	req := &provider.NativeRequest{Model: "gemini-test", Body: []byte(messagesBody)}
	for name, call := range map[string]func() error{
		"Messages":       func() error { _, err := r.a.Messages(t.Context(), req); return err },
		"MessagesStream": func() error { _, err := r.a.MessagesStream(t.Context(), req); return err },
	} {
		var ge *gwerr.Error
		err := call()
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest || ge.Code != "messages_unsupported_model" {
			t.Errorf("%s err = %v, want bad_request messages_unsupported_model", name, err)
		}
	}
	if n := len(up.requests()); n != 0 {
		t.Errorf("%d upstream calls, want none", n)
	}
}

func TestMessagesNativeDetected(t *testing.T) {
	p := New()
	if _, ok := p.(provider.MessagesNative); !ok {
		t.Error("*Adapter is not a provider.MessagesNative")
	}
	if _, ok := p.(provider.ConnectionTester); !ok {
		t.Error("*Adapter is not a provider.ConnectionTester")
	}
	if !p.Manifest().Supports("messages") {
		t.Error("manifest does not declare the messages capability")
	}
}

func TestSupportsNativeModel(t *testing.T) {
	a := &Adapter{}
	for model, want := range map[string]bool{"claude-sonnet-4-5": true, "gemini-2.5-flash": false} {
		if got := a.SupportsNativeModel(model); got != want {
			t.Errorf("%s: %v", model, got)
		}
	}
}
