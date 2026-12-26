package anthropic

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

func nativeAdapter(t *testing.T, h http.HandlerFunc) provider.MessagesNative {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p := New()
	pool := provider.StaticPool(provider.Credential{ID: "c", Secret: secrets.NewSecret("test-secret")})
	if err := p.Init(provider.Config{BaseURL: srv.URL}, pool); err != nil {
		t.Fatal(err)
	}
	return p.(provider.MessagesNative)
}

func TestNativeMessagesForwardsOnlyAllowedHeaders(t *testing.T) {
	var hdr http.Header
	var body string
	a := nativeAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hdr, body = r.Header.Clone(), string(b)
		_, _ = io.WriteString(w, `{"usage":{"input_tokens":2,"output_tokens":3,"cache_read_input_tokens":4}}`)
	})
	resp, err := a.Messages(context.Background(), &provider.NativeRequest{
		Body: []byte(`{"model":"alias","stream":true}`), Model: "up",
		Header: http.Header{"Anthropic-Beta": {"b1"}, "X-Other": {"no"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if body != `{"model":"up","stream":false}` || hdr.Get("anthropic-beta") != "b1" || hdr.Get("x-other") != "" ||
		hdr.Get("x-api-key") != "test-secret" || hdr.Get("anthropic-version") == "" {
		t.Fatalf("body %s headers %v", body, hdr)
	}
	if resp.Usage == nil || resp.Usage.PromptTokens != 6 || resp.Usage.TotalTokens != 9 {
		t.Fatalf("usage %+v", resp.Usage)
	}
}

func TestNativeMessagesStreamFailsAtOpen(t *testing.T) {
	for name, reply := range map[string]string{
		"error frame": "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"busy\"}}\n\n",
		"empty body":  "",
	} {
		a := nativeAdapter(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) })
		_, err := a.MessagesStream(context.Background(), &provider.NativeRequest{Body: []byte(`{}`), Model: "up"})
		var ge *gwerr.Error
		if !errors.As(err, &ge) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestCountMessagesTokens(t *testing.T) {
	var path, body string
	a := nativeAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, body = r.URL.Path, string(b)
		_, _ = io.WriteString(w, `{"input_tokens":14}`)
	}).(provider.MessagesTokenCounter)
	n, err := a.CountMessagesTokens(context.Background(), &provider.NativeRequest{Body: []byte(`{"model":"alias"}`), Model: "up", Header: http.Header{}})
	if err != nil || n != 14 || path != "/v1/messages/count_tokens" || body != `{"model":"up"}` {
		t.Fatalf("%d %v %s %s", n, err, path, body)
	}
}
