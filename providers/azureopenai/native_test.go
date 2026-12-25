package azureopenai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
)

func TestResponsesUsesTheV1PathAndKeyHeader(t *testing.T) {
	var path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.RequestURI(), r.Header.Get("api-key")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	p := New()
	pool := provider.StaticPool(provider.Credential{ID: "c", Secret: secrets.NewSecret("test-secret")})
	if err := p.Init(provider.Config{BaseURL: srv.URL}, pool); err != nil {
		t.Fatal(err)
	}
	_, err := p.(provider.ResponsesNative).Responses(context.Background(), &provider.NativeRequest{Body: []byte(`{}`), Model: "dep"})
	if err != nil || path != "/openai/v1/responses" || key != "test-secret" {
		t.Fatalf("%v path %q key %q", err, path, key)
	}
}
