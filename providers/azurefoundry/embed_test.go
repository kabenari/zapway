package azurefoundry

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/pkg/provider"
)

func TestAzureFoundryEmbedPath(t *testing.T) {
	var uri, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		uri, key = r.URL.RequestURI(), r.Header.Get("api-key")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"index":0,"embedding":[1]}],"model":"m"}`)
	}))
	t.Cleanup(srv.Close)

	p := New()
	emb, ok := p.(provider.Embedder)
	if !ok {
		t.Fatal("azure-foundry must implement provider.Embedder")
	}
	pool := provider.StaticPool(provider.Credential{ID: "k", Secret: secrets.NewSecret("foundry-test-key")})
	// The admin's base URL carries the /models prefix (AllowBasePath).
	if err := p.Init(provider.Config{Slug: "fy", BaseURL: srv.URL + "/models", AuthMode: "api_key"}, pool); err != nil {
		t.Fatal(err)
	}
	var req canonical.EmbeddingRequest
	if err := json.Unmarshal([]byte(`{"model":"text-embedding-3-small","input":"x"}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := emb.Embed(t.Context(), &req); err != nil {
		t.Fatal(err)
	}
	if want := "/models/embeddings?api-version=" + DefaultAPIVersion; uri != want {
		t.Fatalf("uri = %q, want %q", uri, want)
	}
	if key != "foundry-test-key" {
		t.Fatal("api-key header was not sent")
	}
}
