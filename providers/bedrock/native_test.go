package bedrock

import (
	"testing"

	"github.com/zapway/zapway/pkg/provider"
)

func TestSupportsNativeModel(t *testing.T) {
	f := New().(provider.NativeModelFilter)
	for model, want := range map[string]bool{
		"anthropic.claude-sonnet-v1:0":                                  true,
		"us.anthropic.claude-sonnet-v1:0":                               true,
		"amazon.nova-pro-v1:0":                                          false,
		"arn:aws:bedrock:us-east-1:1:application-inference-profile/abc": false,
	} {
		if got := f.SupportsNativeModel(model); got != want {
			t.Errorf("%s: %v", model, got)
		}
	}
}
