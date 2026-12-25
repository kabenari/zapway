package azureopenai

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

func TestAzureOpenAIEmbedPath(t *testing.T) {
	var uri, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		uri, key = r.URL.RequestURI(), r.Header.Get("api-key")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"index":0,"embedding":[1]}],"model":"m"}`)
	}))
	t.Cleanup(srv.Close)

	p := New()
	if _, ok := p.(provider.Embedder); !ok {
		t.Fatal("azure-openai must implement provider.Embedder")
	}
	pool := provider.StaticPool(provider.Credential{ID: "k", Secret: secrets.NewSecret("azure-test-key")})
	if err := p.Init(provider.Config{Slug: "az", BaseURL: srv.URL, AuthMode: "api_key"}, pool); err != nil {
		t.Fatal(err)
	}
	var req canonical.EmbeddingRequest
	if err := json.Unmarshal([]byte(`{"model":"my dep","input":"x"}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := p.(provider.Embedder).Embed(t.Context(), &req); err != nil {
		t.Fatal(err)
	}
	if want := "/openai/deployments/my%20dep/embeddings?api-version=" + DefaultAPIVersion; uri != want {
		t.Fatalf("uri = %q, want %q", uri, want)
	}
	if key != "azure-test-key" {
		t.Fatal("api-key header was not sent")
	}
}
