package openai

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

func nativeAdapter(t *testing.T, h http.HandlerFunc) provider.ResponsesNative {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	p := New()
	pool := provider.StaticPool(provider.Credential{ID: "c", Secret: secrets.NewSecret("test-secret")})
	if err := p.Init(provider.Config{BaseURL: srv.URL + "/v1"}, pool); err != nil {
		t.Fatal(err)
	}
	return p.(provider.ResponsesNative)
}

func TestResponsesForwardsAndReadsUsage(t *testing.T) {
	const reply = `{"id":"r","usage":{"input_tokens":5,"output_tokens":3,"input_tokens_details":{"cached_tokens":2}}}`
	var path, body string
	a := nativeAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, body = r.URL.Path, string(b)
		_, _ = io.WriteString(w, reply)
	})
	resp, err := a.Responses(context.Background(), &provider.NativeRequest{Body: []byte(`{"model":"alias","x":"<y>"}`), Model: "up"})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/responses" || body != `{"model":"up","stream":false,"x":"<y>"}` || string(resp.Body) != reply {
		t.Fatalf("path %s body %s reply %s", path, body, resp.Body)
	}
	if u := resp.Usage; u == nil || u.TotalTokens != 8 || u.CachedTokens != 2 {
		t.Fatalf("usage %+v", u)
	}
}

func TestResponsesStreamErrorFirstFailsAtOpen(t *testing.T) {
	a := nativeAdapter(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow\"}}}\n\n")
	})
	_, err := a.ResponsesStream(context.Background(), &provider.NativeRequest{Body: []byte(`{}`), Model: "up"})
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge.Kind != gwerr.KindQuota {
		t.Fatalf("got %v", err)
	}
}

func TestResponsesStreamPassesBytes(t *testing.T) {
	const reply = ": ping\n\nevent: response.created\r\ndata: {\"type\":\"response.created\"}\r\n\r\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":6}}}\n\n"
	a := nativeAdapter(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) })
	st, err := a.ResponsesStream(context.Background(), &provider.NativeRequest{Body: []byte(`{}`), Model: "up"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	got, err := io.ReadAll(st)
	if err != nil || string(got) != reply {
		t.Fatalf("%q, %v", got, err)
	}
	if u := st.Usage(); u == nil || u.TotalTokens != 10 {
		t.Fatalf("usage %+v", u)
	}
}
