// Package azurefoundry is the Azure AI Foundry model inference provider (type
// "azure-foundry"). It is a thin wrapper over providers/internal/azure, which
// wraps the shared openaicompat adapter. The model stays in the request body
// and the path is /chat/completions under the admin's base URL.
package azurefoundry

import (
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
		panic(fmt.Sprintf("azurefoundry: embedded manifest is invalid: %v", err))
	}
	return m
})

// DefaultAPIVersion is the Foundry api-version used when none is set.
const DefaultAPIVersion = "2024-05-01-preview"

func spec() azure.Spec {
	return azure.Spec{
		Manifest: manifest(),
		ChatPath: func(_, apiVersion string) string {
			p := "/chat/completions"
			if apiVersion != "" {
				p += "?api-version=" + url.QueryEscape(apiVersion)
			}
			return p
		},
		EmbeddingsPath: func(_, apiVersion string) string {
			p := "/embeddings"
			if apiVersion != "" {
				p += "?api-version=" + url.QueryEscape(apiVersion)
			}
			return p
		},
		DefaultAPIVersion: DefaultAPIVersion,
		DefaultKeyHeader:  "api-key",
		AllowBasePath:     true,
	}
}

// New returns an unconfigured Azure AI Foundry provider. It is a provider.Factory.
func New() provider.Provider { return azure.New(spec()) }

func init() { provider.Register(New) }
