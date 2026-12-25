package bedrock

import (
	"encoding/json"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/pkg/provider/conformance"
)

// TestConformance replays testdata under access_key. The harness checks that
// the credential reaches the upstream request: with SigV4 only the access key
// id travels (in Authorization), so that is the marker, and the secret access
// key and session token must appear nowhere.
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{
		Factory:          func() provider.Provider { return New() },
		FixturesDir:      "testdata",
		AuthMode:         modeAccessKey,
		Settings:         json.RawMessage(testSettings),
		Secret:           accessKeyBlob(true),
		CredentialMarker: testKeyID,
		LeakMarkers:      []string{testSecretKey, testToken},
	})
}

// TestConformanceIAMRole replays the same fixtures with credentials from the
// default chain (fake environment keys).
func TestConformanceIAMRole(t *testing.T) {
	hermeticEnv(t)
	setChainKeys(t)
	conformance.Run(t, conformance.Suite{
		Factory:     func() provider.Provider { return New() },
		FixturesDir: "testdata",
		AuthMode:    modeIAMRole,
		Settings:    json.RawMessage(testSettings),
		LeakMarkers: []string{testSecretKey},
	})
}

// TestConformanceAssumeRole replays the same fixtures with credentials from a
// fake STS AssumeRole.
func TestConformanceAssumeRole(t *testing.T) {
	hermeticEnv(t)
	setChainKeys(t)
	sts := newFakeSTS(t)
	conformance.Run(t, conformance.Suite{
		Factory:     func() provider.Provider { return New(WithSTSEndpoint(sts.URL)) },
		FixturesDir: "testdata",
		AuthMode:    modeAssumeRole,
		Settings:    json.RawMessage(assumeSetting),
		LeakMarkers: []string{testSecretKey, tempSecretKey, tempToken},
	})
}
