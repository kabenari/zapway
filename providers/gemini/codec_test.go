package gemini

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
)

func codecRequest(t *testing.T) *canonical.ChatRequest {
	t.Helper()
	var req canonical.ChatRequest
	if err := json.Unmarshal([]byte(`{"model":"gemini-test","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}],"temperature":0.2}`), &req); err != nil {
		t.Fatal(err)
	}
	return &req
}

// TestCodecMatchesAdapter pins each exported wrapper to the unexported path the
// adapter itself uses.
func TestCodecMatchesAdapter(t *testing.T) {
	t.Run("BuildRequest", func(t *testing.T) {
		req := codecRequest(t)
		want, err := buildRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BuildRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("BuildRequest = %s, want %s", got, want)
		}
	})

	t.Run("DecodeResponse", func(t *testing.T) {
		raw := []byte(`{"responseId":"r1","candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"}]}`)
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
	})

	t.Run("OpenStream", func(t *testing.T) {
		frame := "data: {\"responseId\":\"r1\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}]}\n\n"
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
		frame := "data: {\"error\":{\"code\":429,\"message\":\"slow down\",\"status\":\"RESOURCE_EXHAUSTED\"}}\n\n"
		st, err := OpenStream(io.NopCloser(strings.NewReader(frame)))
		if err == nil || st != nil {
			t.Fatalf("OpenStream = (%v, %v), want an error and no stream", st, err)
		}
	})

	t.Run("MapError and ParseGoogleError", func(t *testing.T) {
		body := []byte(`{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`)
		resp := &http.Response{StatusCode: 429, Header: http.Header{}}
		want, got := mapError(resp, body), MapError(resp, body)
		if got.Kind != want.Kind || got.Code != want.Code || got.Message != want.Message {
			t.Errorf("MapError = %+v, want %+v", got, want)
		}
		if !ParseGoogleError(body) {
			t.Error("ParseGoogleError(google body) = false")
		}
		if ParseGoogleError([]byte(`<html>`)) || ParseGoogleError([]byte(`{"type":"error"}`)) {
			t.Error("ParseGoogleError accepted a non-Google body")
		}
	})
}
