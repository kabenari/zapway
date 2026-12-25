package vertex

import (
	"encoding/json"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
)

// The key itself never reaches the upstream request: Vertex sees a bearer
// token. So the credential marker is the fake access token each mode hands out,
// and the key material is a leak marker.

// TestConformance replays testdata under service_account_key against a fake
// token endpoint.
func TestConformance(t *testing.T) {
	g := newFakeGoogle(t, newClock())
	conformance.Run(t, conformance.Suite{
		Factory:          func() provider.Provider { return New(g.options()...) },
		FixturesDir:      "testdata",
		AuthMode:         modeKey,
		Settings:         json.RawMessage(testSettings),
		Secret:           keyJSON(),
		CredentialMarker: fakeAccessTok,
		LeakMarkers:      []string{keyID, "PRIVATE KEY"},
	})
}

// TestConformanceADC replays the same fixtures with fake Application Default
// Credentials.
func TestConformanceADC(t *testing.T) {
	g := newFakeGoogle(t, newClock())
	conformance.Run(t, conformance.Suite{
		Factory: func() provider.Provider {
			return New(append(g.options(), adcLoaderOf(adcCreds(adcSAJSON(), fakeADCToken), nil))...)
		},
		FixturesDir:      "testdata",
		AuthMode:         modeADC,
		Settings:         json.RawMessage(testSettings),
		CredentialMarker: fakeADCToken,
		LeakMarkers:      []string{keyID, "PRIVATE KEY"},
	})
}

// TestConformanceImpersonation replays the same fixtures with a fake IAM
// Credentials server minting the token.
func TestConformanceImpersonation(t *testing.T) {
	g := newFakeGoogle(t, newClock())
	conformance.Run(t, conformance.Suite{
		Factory: func() provider.Provider {
			return New(append(g.options(), adcLoaderOf(adcCreds(adcSAJSON(), fakeADCToken), nil))...)
		},
		FixturesDir:      "testdata",
		AuthMode:         modeImpersonation,
		Settings:         json.RawMessage(impersonateSet),
		CredentialMarker: fakeImpersTok,
		LeakMarkers:      []string{keyID, "PRIVATE KEY"},
	})
}
