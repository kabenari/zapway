package conformance_test

import (
	"context"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
	"github.com/zapway/zapway/pkg/provider/providertest"
)

// listsNoInterface lists "embeddings" in its manifest without implementing
// provider.Embedder.
type listsNoInterface struct{ provider.Provider }

func (p listsNoInterface) Manifest() provider.Manifest {
	m := p.Provider.Manifest()
	m.Capabilities = append(append([]provider.Capability(nil), m.Capabilities...), provider.CapEmbeddings)
	return m
}

// embedsUnlisted implements provider.Embedder without listing the capability.
type embedsUnlisted struct{ provider.Provider }

func (embedsUnlisted) Embed(context.Context, *canonical.EmbeddingRequest) (*canonical.EmbeddingResponse, error) {
	return nil, provider.ErrNotSupported
}

func TestCapabilitiesMatchInterfaces(t *testing.T) {
	const check = "capabilities_match_interfaces"
	tests := []struct {
		name    string
		factory func() provider.Provider
		wantErr bool
	}{
		{"healthy fake", providertest.New, false},
		{"lists embeddings without Embedder", func() provider.Provider { return listsNoInterface{providertest.New()} }, true},
		{"implements Embedder without listing it", func() provider.Provider { return embedsUnlisted{providertest.New()} }, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := conformance.Verify(context.Background(), conformance.Suite{Factory: tc.factory, FixturesDir: fakeFixtures})
			r, ok := rep.Result(check)
			if !ok {
				t.Fatalf("%s did not run", check)
			}
			if (r.Err != nil) != tc.wantErr {
				t.Fatalf("%s err = %v, wantErr %v", check, r.Err, tc.wantErr)
			}
		})
	}
}
