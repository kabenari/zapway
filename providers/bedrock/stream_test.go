package bedrock

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go/eventstream"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// esFrame is one eventstream frame to encode.
type esFrame struct {
	event, exception string
	payload          string
}

func ev(name, payload string) esFrame  { return esFrame{event: name, payload: payload} }
func exc(name, payload string) esFrame { return esFrame{exception: name, payload: payload} }

// encodeFrames encodes frames with the SDK encoder, so the tests exercise the
// real framing (lengths and CRCs).
func encodeFrames(t *testing.T, frames ...esFrame) []byte {
	t.Helper()
	var out bytes.Buffer
	enc := eventstream.NewEncoder()
	for _, f := range frames {
		var m eventstream.Message
		m.Headers.Set(":content-type", eventstream.StringValue("application/json"))
		if f.exception != "" {
			m.Headers.Set(":message-type", eventstream.StringValue("exception"))
			m.Headers.Set(":exception-type", eventstream.StringValue(f.exception))
		} else {
			m.Headers.Set(":message-type", eventstream.StringValue("event"))
			m.Headers.Set(":event-type", eventstream.StringValue(f.event))
		}
		m.Payload = []byte(f.payload)
		if err := enc.Encode(&out, m); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func chatReq() *canonical.ChatRequest {
	return &canonical.ChatRequest{Model: "anthropic.claude-test-v1:0", Messages: []canonical.Message{msg(canonical.RoleUser, "hi")}}
}

// drain reads events until an error; the error is returned with the events.
func drain(t *testing.T, st canonical.Stream) ([]canonical.Event, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var evs []canonical.Event
	for {
		e, err := st.Next(ctx)
		if err != nil {
			return evs, err
		}
		evs = append(evs, e)
	}
}

func streamAdapter(t *testing.T, body []byte) (*Adapter, *fakeRuntime) {
	t.Helper()
	hermeticEnv(t)
	rt := newFakeRuntime(t, 200, map[string]string{"Content-Type": "application/vnd.amazon.eventstream", "x-amzn-requestid": "req-1"}, body)
	return initAdapter(t, "access_key", testSettings, rt.URL, keyPool(accessKeyBlob(false))), rt
}

func TestConverseStreamEvents(t *testing.T) {
	body := encodeFrames(t,
		ev("messageStart", `{"role":"assistant"}`),
		ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"think"}}}`),
		ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"c2ln"}}}`),
		ev("contentBlockStop", `{"contentBlockIndex":0}`),
		ev("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"hello"}}`),
		ev("contentBlockStop", `{"contentBlockIndex":1}`),
		ev("contentBlockStart", `{"contentBlockIndex":2,"start":{"toolUse":{"toolUseId":"t1","name":"weather"}}}`),
		ev("contentBlockDelta", `{"contentBlockIndex":2,"delta":{"toolUse":{"input":"{\"city\":"}}}`),
		ev("contentBlockDelta", `{"contentBlockIndex":2,"delta":{"toolUse":{"input":"\"Paris\"}"}}}`),
		ev("contentBlockStop", `{"contentBlockIndex":2}`),
		ev("contentBlockStart", `{"contentBlockIndex":3,"start":{"toolUse":{"toolUseId":"t2","name":"time"}}}`),
		ev("contentBlockDelta", `{"contentBlockIndex":3,"delta":{"toolUse":{"input":"{}"}}}`),
		ev("messageStop", `{"stopReason":"tool_use"}`),
		ev("metadata", `{"usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15,"cacheReadInputTokens":4,"cacheWriteInputTokens":2},"metrics":{"latencyMs":1}}`),
	)
	a, rt := streamAdapter(t, body)
	st, err := a.ChatStream(context.Background(), chatReq())
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	defer func() { _ = st.Close() }()
	evs, err := drain(t, st)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("end of stream = %v, want io.EOF", err)
	}
	if got := rt.all()[0].Path; !strings.HasSuffix(got, "/converse-stream") {
		t.Errorf("path = %q", got)
	}
	want := []canonical.Event{
		{Type: canonical.EventStart, ID: "req-1", Model: "anthropic.claude-test-v1:0"},
		{Type: canonical.EventDelta, Delta: canonical.Delta{Role: canonical.RoleAssistant}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{Reasoning: "think"}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ReasoningSignature: "c2ln"}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{Text: "hello"}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 0, ID: "t1", Name: "weather"}}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 0, Arguments: `{"city":`}}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 0, Arguments: `"Paris"}`}}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 1, ID: "t2", Name: "time"}}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 1, Arguments: `{}`}}},
		{Type: canonical.EventFinish, FinishReason: canonical.FinishToolCalls},
		{Type: canonical.EventUsage, Usage: &canonical.Usage{PromptTokens: 16, CompletionTokens: 5, TotalTokens: 21, CachedTokens: 4, CacheCreationTokens: 2}},
	}
	if !reflect.DeepEqual(evs, want) {
		t.Errorf("events:\n got %+v\nwant %+v", evs, want)
	}
}

func TestConverseStreamNoMetadataNoUsage(t *testing.T) {
	a, _ := streamAdapter(t, encodeFrames(t,
		ev("messageStart", `{"role":"assistant"}`),
		ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"x"}}`),
		ev("messageStop", `{"stopReason":"end_turn"}`),
	))
	st, err := a.ChatStream(context.Background(), chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	evs, err := drain(t, st)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
	for _, e := range evs {
		if e.Type == canonical.EventUsage {
			t.Errorf("unexpected usage event %+v", e)
		}
	}
}

func TestConverseStreamMissingMessageStopIsRetryable(t *testing.T) {
	a, _ := streamAdapter(t, encodeFrames(t,
		ev("messageStart", `{"role":"assistant"}`),
		ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"partial"}}`),
	))
	st, err := a.ChatStream(context.Background(), chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	evs, err := drain(t, st)
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable {
		t.Fatalf("err = %v, want retryable gwerr", err)
	}
	if len(evs) == 0 {
		t.Error("events before the cut were lost")
	}
}

func TestChatStreamFirstFrameException(t *testing.T) {
	cases := []struct {
		exception string
		want      gwerr.Kind
	}{
		{"throttlingException", gwerr.KindQuota},
		{"validationException", gwerr.KindBadRequest},
		{"modelStreamErrorException", gwerr.KindRetryable},
	}
	for _, c := range cases {
		t.Run(c.exception, func(t *testing.T) {
			hermeticEnv(t)
			rt := newFakeRuntime(t, 200, map[string]string{"Content-Type": "application/vnd.amazon.eventstream"},
				encodeFrames(t, exc(c.exception, `{"message":"synthetic"}`)))
			pool := newRecordingPool(accessKeyBlob(false))
			a := initAdapter(t, "access_key", testSettings, rt.URL, pool)
			st, err := a.ChatStream(context.Background(), chatReq())
			if st != nil {
				t.Fatal("stream returned with an open-time exception")
			}
			var ge *gwerr.Error
			if !errors.As(err, &ge) {
				t.Fatalf("err = %v", err)
			}
			// Exception frames are named in lowerCamel on the wire; kinds must
			// still resolve through the table or the status fallback.
			if ge.Kind != c.want {
				t.Errorf("kind = %s, want %s", ge.Kind, c.want)
			}
			if n := len(pool.all()); n != 1 {
				t.Errorf("Report calls = %d, want 1", n)
			}
		})
	}
}

func TestChatStreamMidStreamException(t *testing.T) {
	hermeticEnv(t)
	body := encodeFrames(t,
		ev("messageStart", `{"role":"assistant"}`),
		ev("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"a"}}`),
		exc("modelStreamErrorException", `{"message":"synthetic"}`),
	)
	rt := newFakeRuntime(t, 200, map[string]string{"x-amzn-requestid": "r"}, body)
	pool := newRecordingPool(accessKeyBlob(false))
	a := initAdapter(t, "access_key", testSettings, rt.URL, pool)
	st, err := a.ChatStream(context.Background(), chatReq())
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	defer func() { _ = st.Close() }()
	evs, err := drain(t, st)
	var ge *gwerr.Error
	if !errors.As(err, &ge) {
		t.Fatalf("err = %v, want *gwerr.Error", err)
	}
	if len(evs) != 3 {
		t.Errorf("got %d events before the exception, want 3", len(evs))
	}
	// The pool saw one report, at open, and it was a success: a mid-stream
	// exception is not a credential failure.
	reps := pool.all()
	if len(reps) != 1 || reps[0].Err != nil {
		t.Errorf("pool reports = %+v, want a single success", reps)
	}
	// The failure is sticky and is not retried by the adapter.
	if _, err2 := st.Next(context.Background()); err2 == nil {
		t.Error("Next after failure returned no error")
	}
	if n := len(rt.all()); n != 1 {
		t.Errorf("upstream calls = %d, want 1", n)
	}
}

func TestMapError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		typ    string
		body   string
		want   gwerr.Kind
	}{
		{"throttling", 429, "ThrottlingException", `{"message":"slow"}`, gwerr.KindQuota},
		{"service quota", 400, "ServiceQuotaExceededException", `{"message":"q"}`, gwerr.KindQuota},
		{"access denied", 403, "AccessDeniedException", `{"message":"no"}`, gwerr.KindAuth},
		{"unrecognized client", 403, "UnrecognizedClientException", `{"message":"no"}`, gwerr.KindAuth},
		{"expired token", 400, "ExpiredTokenException", `{"message":"old"}`, gwerr.KindAuth},
		{"validation", 400, "ValidationException", `{"message":"bad"}`, gwerr.KindBadRequest},
		{"not found", 404, "ResourceNotFoundException", `{"message":"gone"}`, gwerr.KindBadRequest},
		{"model timeout", 408, "ModelTimeoutException", `{"message":"t"}`, gwerr.KindRetryable},
		{"model not ready", 429, "ModelNotReadyException", `{"message":"t"}`, gwerr.KindRetryable},
		{"service unavailable", 503, "ServiceUnavailableException", `{"message":"t"}`, gwerr.KindRetryable},
		{"internal", 500, "InternalServerException", `{"message":"t"}`, gwerr.KindRetryable},
		{"type suffix stripped", 429, "ThrottlingException:http://internal.amazon.com/coral/com.amazon.bedrock/", `{"message":"slow"}`, gwerr.KindQuota},
		{"type from body", 400, "", `{"__type":"com.amazon#ValidationException","message":"bad"}`, gwerr.KindBadRequest},
		{"unknown type uses status", 502, "WeirdException", `{"message":"x"}`, gwerr.KindRetryable},
	}
	a := New().(*Adapter)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			if c.typ != "" {
				h.Set("x-amzn-errortype", c.typ)
			}
			ge := a.MapError(&http.Response{StatusCode: c.status, Header: h}, []byte(c.body))
			if ge == nil || ge.Kind != c.want {
				t.Fatalf("kind = %+v, want %s", ge, c.want)
			}
		})
	}

	t.Run("unparseable body gets a fixed message", func(t *testing.T) {
		body := "<html>secret prompt echo sk-notreal</html>"
		ge := a.MapError(&http.Response{StatusCode: 502, Header: http.Header{}}, []byte(body))
		if ge.Message != unparseableMessage {
			t.Errorf("message = %q", ge.Message)
		}
		if strings.Contains(ge.Error(), "prompt echo") {
			t.Errorf("raw body leaked into the error: %v", ge)
		}
	})
	t.Run("Retry-After honoured", func(t *testing.T) {
		h := http.Header{"X-Amzn-Errortype": []string{"ThrottlingException"}, "Retry-After": []string{"7"}}
		ge := a.MapError(&http.Response{StatusCode: 429, Header: h}, []byte(`{"message":"slow"}`))
		if ge.RetryAfter != 7*time.Second {
			t.Errorf("RetryAfter = %v", ge.RetryAfter)
		}
	})
}

func TestMessagesBodyRewrite(t *testing.T) {
	in := `{"model":"claude-x","stream":true,"max_tokens":10,` +
		`"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"SIG/+=abc"}]},{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}],` +
		`"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":2}],"anthropic_beta":["existing-beta"]}`
	h := http.Header{"Anthropic-Beta": []string{"effort-2025-11-24, context-1m-2025-08-07", "existing-beta"}, "X-Api-Key": []string{"leak"}}
	out, err := rewriteMessagesBody([]byte(in), h)
	if err != nil {
		t.Fatal(err)
	}
	var got, orig map[string]json.RawMessage
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(in), &orig)

	for _, k := range []string{"model", "stream"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s not removed", k)
		}
	}
	if string(got["anthropic_version"]) != `"bedrock-2023-05-31"` {
		t.Errorf("anthropic_version = %s", got["anthropic_version"])
	}
	if string(got["anthropic_beta"]) != `["existing-beta","effort-2025-11-24","context-1m-2025-08-07"]` {
		t.Errorf("anthropic_beta = %s", got["anthropic_beta"])
	}
	for _, k := range []string{"max_tokens", "messages", "tools"} {
		if !bytes.Equal(got[k], orig[k]) {
			t.Errorf("field %s changed:\n got %s\nwant %s", k, got[k], orig[k])
		}
	}
	if strings.Contains(string(out), "leak") {
		t.Error("client header value leaked into the body")
	}

	t.Run("version kept when present", func(t *testing.T) {
		out, err := rewriteMessagesBody([]byte(`{"model":"m","anthropic_version":"custom","messages":[]}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), `"anthropic_version":"custom"`) {
			t.Errorf("body = %s", out)
		}
	})
	t.Run("non-object rejected", func(t *testing.T) {
		_, err := rewriteMessagesBody([]byte(`[1]`), nil)
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindBadRequest {
			t.Errorf("err = %v", err)
		}
	})
}

func TestMessagesSendsFilteredRequest(t *testing.T) {
	hermeticEnv(t)
	const reply = `{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":1,"cache_creation_input_tokens":1}}`
	rt := newFakeRuntime(t, 200, map[string]string{"Content-Type": "application/json"}, []byte(reply))
	a := initAdapter(t, "access_key", testSettings, rt.URL, keyPool(accessKeyBlob(false)))
	res, err := a.Messages(context.Background(), &provider.NativeRequest{
		Model:  "us.anthropic.claude-test-v1:0",
		Body:   []byte(`{"model":"x","max_tokens":1,"messages":[]}`),
		Header: http.Header{"Anthropic-Beta": []string{"effort-2025-11-24"}, "Authorization": []string{"Bearer client"}, "X-Gw-Foo": []string{"1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Body) != reply {
		t.Errorf("body not returned as is: %s", res.Body)
	}
	if res.Usage == nil || res.Usage.PromptTokens != 5 || res.Usage.CompletionTokens != 2 || res.Usage.CachedTokens != 1 || res.Usage.CacheCreationTokens != 1 {
		t.Errorf("usage = %+v", res.Usage)
	}
	c := rt.all()[0]
	if !strings.HasSuffix(c.RawPath, "/model/us.anthropic.claude-test-v1%3A0/invoke") {
		t.Errorf("raw path = %s", c.RawPath)
	}
	if v := c.Header.Get("Authorization"); !strings.HasPrefix(v, "AWS4-HMAC-SHA256 ") {
		t.Errorf("client Authorization forwarded: %q", v)
	}
	if c.Header.Get("X-Gw-Foo") != "" || c.Header.Get("Anthropic-Beta") != "" {
		t.Errorf("client headers forwarded: %v", c.Header)
	}
	if !strings.Contains(string(c.Body), `"anthropic_beta":["effort-2025-11-24"]`) {
		t.Errorf("beta not in body: %s", c.Body)
	}
}

func chunk(t *testing.T, anthropicEvent string) esFrame {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString([]byte(anthropicEvent))})
	return ev("chunk", string(b))
}

func TestMessagesStreamReframesSSE(t *testing.T) {
	hermeticEnv(t)
	events := []string{
		`{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":12,"output_tokens":1,"cache_read_input_tokens":3}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	}
	var frames []esFrame
	for _, e := range events {
		frames = append(frames, chunk(t, e))
	}
	rt := newFakeRuntime(t, 200, map[string]string{"Content-Type": "application/vnd.amazon.eventstream"}, encodeFrames(t, frames...))
	a := initAdapter(t, "access_key", testSettings, rt.URL, keyPool(accessKeyBlob(false)))
	st, err := a.MessagesStream(context.Background(), &provider.NativeRequest{Model: "anthropic.claude-test-v1:0", Body: []byte(`{"model":"x","stream":true,"messages":[]}`)})
	if err != nil {
		t.Fatalf("MessagesStream: %v", err)
	}
	defer func() { _ = st.Close() }()
	got, err := io.ReadAll(st)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	types := []string{"message_start", "content_block_delta", "message_delta", "message_stop"}
	for i, e := range events {
		want.WriteString("event: " + types[i] + "\ndata: " + e + "\n\n")
	}
	if string(got) != want.String() {
		t.Errorf("SSE bytes:\n got %q\nwant %q", got, want.String())
	}
	u := st.Usage()
	if u == nil || u.PromptTokens != 15 || u.CachedTokens != 3 || u.CompletionTokens != 9 {
		t.Errorf("usage = %+v", u)
	}
	if !strings.HasSuffix(rt.all()[0].Path, "/invoke-with-response-stream") {
		t.Errorf("path = %s", rt.all()[0].Path)
	}
}

func TestMessagesStreamFirstFrameException(t *testing.T) {
	hermeticEnv(t)
	rt := newFakeRuntime(t, 200, nil, encodeFrames(t, exc("throttlingException", `{"message":"slow"}`)))
	a := initAdapter(t, "access_key", testSettings, rt.URL, keyPool(accessKeyBlob(false)))
	st, err := a.MessagesStream(context.Background(), &provider.NativeRequest{Model: "m", Body: []byte(`{"messages":[]}`)})
	var ge *gwerr.Error
	if st != nil || !errors.As(err, &ge) || ge.Kind != gwerr.KindQuota {
		t.Fatalf("st=%v err=%v, want a quota error from MessagesStream", st, err)
	}
}

func TestMessagesStreamMidStreamErrorEvent(t *testing.T) {
	hermeticEnv(t)
	body := encodeFrames(t,
		chunk(t, `{"type":"message_start","message":{"usage":{"input_tokens":2,"output_tokens":0}}}`),
		exc("modelStreamErrorException", `{"message":"boom"}`),
	)
	rt := newFakeRuntime(t, 200, nil, body)
	a := initAdapter(t, "access_key", testSettings, rt.URL, keyPool(accessKeyBlob(false)))
	st, err := a.MessagesStream(context.Background(), &provider.NativeRequest{Model: "m", Body: []byte(`{"messages":[]}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	got, err := io.ReadAll(st)
	if err != nil {
		t.Fatalf("Read returned %v, want a clean EOF after an error event", err)
	}
	if !strings.Contains(string(got), "event: error\ndata: {\"type\":\"error\"") {
		t.Errorf("no Anthropic error event in %q", got)
	}
	if u := st.Usage(); u == nil || u.PromptTokens != 2 {
		t.Errorf("usage after error = %+v", u)
	}
	if n := len(rt.all()); n != 1 {
		t.Errorf("upstream calls = %d, want 1 (no retry)", n)
	}
}
