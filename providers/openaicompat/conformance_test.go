package openaicompat

import (
	"context"
	"strings"
	"testing"

	"github.com/zapway/zapway/pkg/provider/conformance"
)

// TestConformance replays testdata under the first auth mode (api_key).
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{Factory: Factory, FixturesDir: "testdata"})
}

// TestConformanceAuthModeNone replays the same fixtures with no authentication
// (Ollama, local vLLM). The credential_used checks must be skipped because the
// mode has no secret field.
func TestConformanceAuthModeNone(t *testing.T) {
	rep := conformance.Verify(context.Background(), conformance.Suite{
		Factory: Factory, FixturesDir: "testdata", AuthMode: "none",
	})
	for _, f := range rep.Failures() {
		t.Errorf("%s: %v", f.Name, f.Err)
	}
	if !rep.Verified {
		t.Fatal("report not verified under auth mode none")
	}
	var skipped int
	for _, r := range rep.Results {
		if strings.HasPrefix(r.Name, "credential_used/") {
			if r.Skipped == "" {
				t.Errorf("%s was not skipped in a mode without a secret", r.Name)
			}
			skipped++
		}
	}
	if skipped == 0 {
		t.Error("no credential_used checks seen; the fixtures did not run")
	}
}
