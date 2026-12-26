package all_test

import (
	"encoding/json"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
	_ "github.com/zapway/zapway/providers/all"
)

func TestAllRegistersBuiltinProviders(t *testing.T) {
	for _, tc := range []struct{ id, base, settings string }{
		{"openai", "", ""},
		{"openai-compatible", "http://localhost:11434/v1", ""},
		{"anthropic", "", ""},
		{"gemini", "", ""},
		{"deepgram", "", ""},
		{"elevenlabs", "", ""},
		{"typesafe", "", ""},
		{"azure-openai", "https://synthetic.openai.azure.com", ""},
		{"azure-foundry", "https://synthetic.services.ai.azure.com/models", ""},
		{"bedrock", "", `{"region":"us-east-1"}`},
		{"vertex", "", `{"project_id":"zw-test-project","region":"us-central1"}`},
	} {
		t.Run(tc.id, func(t *testing.T) {
			p, err := provider.Default().New(tc.id)
			if err != nil {
				t.Fatalf("New(%q): %v", tc.id, err)
			}
			if got := p.Manifest().ID; got != tc.id {
				t.Errorf("manifest id = %q", got)
			}
			cfg := provider.Config{BaseURL: tc.base, AuthMode: firstMode(p)}
			if tc.settings != "" {
				cfg.Settings = json.RawMessage(tc.settings)
			}
			if err := p.Init(cfg, provider.StaticPool()); err != nil {
				t.Errorf("Init: %v", err)
			}
		})
	}
}

func firstMode(p provider.Provider) string { return p.Manifest().AuthModes[0].ID }
