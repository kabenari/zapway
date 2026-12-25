// Package azureopenai is the Azure OpenAI provider (type "azure-openai"). It is
// a thin wrapper over providers/internal/azure, which wraps the shared
// openaicompat adapter. A deployment name is the upstream model id, and the
// path is /openai/deployments/{deployment}/chat/completions.
package azureopenai

import (
	"context"
	_ "embed" // manifest.yaml
	"fmt"
	"net/url"
	"sync"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/azure"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("azureopenai: embedded manifest is invalid: %v", err))
	}
	return m
})

// DefaultAPIVersion is the Azure OpenAI api-version used when none is set.
const DefaultAPIVersion = "2024-10-21"

func spec() azure.Spec {
	return azure.Spec{
		Manifest: manifest(),
		ChatPath: func(model, apiVersion string) string {
			p := "/openai/deployments/" + model + "/chat/completions"
			if apiVersion != "" {
				p += "?api-version=" + url.QueryEscape(apiVersion)
			}
			return p
		},
		EmbeddingsPath: func(model, apiVersion string) string {
			p := "/openai/deployments/" + model + "/embeddings"
			if apiVersion != "" {
				p += "?api-version=" + url.QueryEscape(apiVersion)
			}
			return p
		},
		DefaultAPIVersion: DefaultAPIVersion,
		DefaultKeyHeader:  "api-key",
	}
}

// responsesPath is Azure's v1 Responses endpoint. It takes the deployment in
// the body's model field and needs no api-version.
const responsesPath = "/openai/v1/responses"

// Adapter is the shared Azure adapter plus native /v1/responses passthrough
// (D1).
type Adapter struct{ *azure.Adapter }

var _ provider.ResponsesNative = Adapter{}

// Responses forwards a Responses body to Azure OpenAI.
func (a Adapter) Responses(ctx context.Context, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	return a.ForwardResponses(ctx, responsesPath, req)
}

// ResponsesStream is the streaming form of Responses.
func (a Adapter) ResponsesStream(ctx context.Context, req *provider.NativeRequest) (provider.NativeStream, error) {
	return a.ForwardResponsesStream(ctx, responsesPath, req)
}

// New returns an unconfigured Azure OpenAI provider. It is a provider.Factory.
func New() provider.Provider { return Adapter{azure.New(spec())} }

func init() { provider.Register(New) }
