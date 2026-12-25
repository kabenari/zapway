package openai

import (
	"testing"

	"github.com/zapway/zapway/pkg/provider/conformance"
)

// TestConformance replays testdata against the OpenAI type.
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{Factory: New, FixturesDir: "testdata"})
}
