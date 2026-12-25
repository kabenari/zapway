package anthropic

import (
	"testing"

	"github.com/zapway/zapway/pkg/provider/conformance"
)

// TestConformance replays testdata under the first auth mode (api_key).
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{Factory: New, FixturesDir: "testdata"})
}
