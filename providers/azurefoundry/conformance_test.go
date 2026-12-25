package azurefoundry

import (
	"encoding/json"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
	"github.com/zapway/zapway/providers/internal/azure"
	"github.com/zapway/zapway/providers/internal/azure/azuretest"
)

// entraSettings are the non-secret settings of the Entra ID modes.
var entraSettings = json.RawMessage(`{"tenant_id":"tenant-synthetic","client_id":"client-synthetic"}`)

// fakeEntraFactory builds the adapter with a fake token credential factory, so
// no AAD call is made. SecretIsToken lets the harness's credential_used check
// see a credential reach upstream; a real token is never a secret.
func fakeEntraFactory() provider.Provider {
	return azure.New(spec(), azure.WithTokenCredentials(&azuretest.Factory{SecretIsToken: true}))
}

// TestConformance replays testdata against the Azure AI Foundry type in api_key mode.
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{Factory: New, FixturesDir: "testdata"})
}

// TestConformanceEntraClientSecret replays the same fixtures in Entra ID client-secret mode.
func TestConformanceEntraClientSecret(t *testing.T) {
	conformance.Run(t, conformance.Suite{
		Factory: fakeEntraFactory, FixturesDir: "testdata",
		AuthMode: "entra_client_secret", Settings: entraSettings,
	})
}

// TestConformanceEntraManagedIdentity replays the same fixtures in managed-identity
// mode. There is no secret, so the credential_used check is skipped.
func TestConformanceEntraManagedIdentity(t *testing.T) {
	conformance.Run(t, conformance.Suite{
		Factory: func() provider.Provider {
			return azure.New(spec(), azure.WithTokenCredentials(&azuretest.Factory{}))
		},
		FixturesDir: "testdata", AuthMode: "entra_managed_identity",
	})
}
