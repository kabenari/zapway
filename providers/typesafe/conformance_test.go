package typesafe

import (
	"testing"

	"github.com/zapway/zapway/pkg/provider/conformance"
)

// TestConformance replays testdata against the adapter.
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{Factory: New, FixturesDir: "testdata"})
}
