// Package openai is the OpenAI provider. It is a thin wrapper over the shared
// providers/openaicompat adapter: it supplies the OpenAI manifest, the default
// base URL and the max_completion_tokens output-limit field.
package openai

import (
	"context"
	_ "embed" // manifest.yaml
	"fmt"
	"sync"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/openaicompat"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic(fmt.Sprintf("openai: embedded manifest is invalid: %v", err))
	}
	return m
})

// Adapter is the shared adapter plus native /v1/responses passthrough (D1).
type Adapter struct{ *openaicompat.Adapter }

var _ provider.ResponsesNative = Adapter{}

// Responses forwards a Responses body to OpenAI.
func (a Adapter) Responses(ctx context.Context, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	return a.ForwardResponses(ctx, "/responses", req)
}

// ResponsesStream is the streaming form of Responses.
func (a Adapter) ResponsesStream(ctx context.Context, req *provider.NativeRequest) (provider.NativeStream, error) {
	return a.ForwardResponsesStream(ctx, "/responses", req)
}

// New returns an unconfigured OpenAI provider. It is a provider.Factory.
// Current OpenAI models reject max_tokens, so the output limit is sent as
// max_completion_tokens.
func New() provider.Provider {
	return Adapter{openaicompat.New(openaicompat.Options{
		Manifest:       manifest(),
		MaxTokensParam: openaicompat.ParamMaxCompletionTokens,
	})}
}

func init() { provider.Register(New) }
