package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

func codecRequest(t *testing.T) *canonical.ChatRequest {
	t.Helper()
	var req canonical.ChatRequest
	if err := json.Unmarshal([]byte(`{"model":"claude-test","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`), &req); err != nil {
		t.Fatal(err)
	}
	return &req
}

// TestCodecMatchesAdapter pins each exported wrapper to the unexported path the
// adapter itself uses.
func TestCodecMatchesAdapter(t *testing.T) {
	t.Run("BuildRequest", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			req := codecRequest(t)
			want, err := buildRequest(req, stream, settings{DefaultMaxTokens: 777})
			if err != nil {
				t.Fatal(err)
			}
			got, err := BuildRequest(req, stream, 777)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("stream=%v: BuildRequest = %s, want %s", stream, got, want)
			}
		}
	})

	t.Run("DecodeResponse", func(t *testing.T) {
		raw := []byte(`{"id":"m1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"a"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1,"cache_read_input_tokens":2}}`)
		want, err := decodeResponse(raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeResponse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("DecodeResponse = %+v, want %+v", got, want)
		}
		if u := UsageFromMessage(raw); u == nil || !reflect.DeepEqual(u, got.Usage) {
			t.Errorf("UsageFromMessage = %+v, want %+v", u, got.Usage)
		}
	})

	t.Run("UsageFromMessage events", func(t *testing.T) {
		if u := UsageFromMessage([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":5,"output_tokens":1}}}`)); u == nil || u.PromptTokens != 5 {
			t.Errorf("message_start usage = %+v", u)
		}
		if u := UsageFromMessage([]byte(`{"type":"message_delta","usage":{"output_tokens":9}}`)); u == nil || u.CompletionTokens != 9 {
			t.Errorf("message_delta usage = %+v", u)
		}
		if u := UsageFromMessage([]byte(`{"type":"ping"}`)); u != nil {
			t.Errorf("usage of a ping = %+v, want nil", u)
		}
		if u := UsageFromMessage([]byte(`not json`)); u != nil {
			t.Errorf("usage of garbage = %+v, want nil", u)
		}
	})

	t.Run("OpenStream", func(t *testing.T) {
		frame := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude-test\",\"usage\":{\"input_tokens\":1}}}\n\n"
		st, err := OpenStream(io.NopCloser(strings.NewReader(frame)))
		if err != nil {
			t.Fatalf("OpenStream: %v", err)
		}
		defer func() { _ = st.Close() }()
		if _, err := st.Next(t.Context()); err != nil {
			t.Errorf("first event: %v", err)
		}
	})

	t.Run("OpenStream first-frame error", func(t *testing.T) {
		frame := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n"
		st, err := OpenStream(io.NopCloser(strings.NewReader(frame)))
		if err == nil || st != nil {
			t.Fatalf("OpenStream = (%v, %v), want an error and no stream", st, err)
		}
	})

	t.Run("OpenStream body that ends before its first event", func(t *testing.T) {
		// Same as Adapter.ChatStream: a transport end before message_stop is a
		// retryable error, returned before any byte reaches the client.
		st, err := OpenStream(io.NopCloser(strings.NewReader("")))
		if err == nil || st != nil {
			t.Fatalf("OpenStream = (%v, %v), want a retryable error", st, err)
		}
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable {
			t.Errorf("err = %v, want kind retryable", err)
		}
	})

	t.Run("MapError StreamError ParseAnthropicError", func(t *testing.T) {
		body := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`)
		resp := &http.Response{StatusCode: 429, Header: http.Header{}}
		want, got := mapError(resp, body), MapError(resp, body)
		if got.Kind != want.Kind || got.Code != want.Code {
			t.Errorf("MapError = %+v, want %+v", got, want)
		}
		if !ParseAnthropicError(body) || ParseAnthropicError([]byte(`{"error":{"code":1}}`)) {
			t.Error("ParseAnthropicError misclassified a body")
		}
		wantS, gotS := streamError(body), StreamError(body)
		if gotS.Kind != wantS.Kind || gotS.Code != wantS.Code {
			t.Errorf("StreamError = %+v, want %+v", gotS, wantS)
		}
	})
}
