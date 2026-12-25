package provider_test

import (
	"strings"
	"testing"

	"github.com/zapway/zapway/pkg/provider"
)

func validManifest() provider.Manifest {
	return provider.Manifest{
		ID:           "demo-ai",
		Name:         "Demo",
		DocsURL:      "https://example.com/docs",
		Capabilities: []provider.Capability{provider.CapChat, provider.CapStream},
		AuthModes: []provider.AuthMode{{
			ID: "api_key", Name: "API key",
			Fields: []provider.Field{{Name: "api_key", Label: "Key", Type: "string", Required: true, Secret: true}},
		}},
	}
}

func TestManifestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*provider.Manifest)
		wantErr string // "" means valid
	}{
		{"valid manifest passes", func(*provider.Manifest) {}, ""},
		{"bad id", func(m *provider.Manifest) { m.ID = "Bad_ID" }, "id"},
		{"id with slash", func(m *provider.Manifest) { m.ID = "a/b" }, "id"},
		{"id too long", func(m *provider.Manifest) { m.ID = strings.Repeat("a", 41) }, "at most 40"},
		{"empty name", func(m *provider.Manifest) { m.Name = "" }, "name is required"},
		{"bad docs url", func(m *provider.Manifest) { m.DocsURL = "ftp://x" }, "docs_url"},
		{"bad default base url", func(m *provider.Manifest) { m.DefaultBaseURL = "not a url" }, "default_base_url"},
		{"good default base url", func(m *provider.Manifest) { m.DefaultBaseURL = "https://api.example.com/v1" }, ""},
		{"base url required without default is valid", func(m *provider.Manifest) { m.BaseURLRequired = true }, ""},
		{"no capabilities", func(m *provider.Manifest) { m.Capabilities = nil }, "capabilities must not be empty"},
		{"no chat capability", func(m *provider.Manifest) { m.Capabilities = []provider.Capability{provider.CapStream} }, "must include"},
		{"unknown capability", func(m *provider.Manifest) {
			m.Capabilities = append(m.Capabilities, "teleport")
		}, "unknown capability"},
		{"duplicate capability", func(m *provider.Manifest) {
			m.Capabilities = append(m.Capabilities, provider.CapChat)
		}, "duplicate capability"},
		{"no auth modes", func(m *provider.Manifest) { m.AuthModes = nil }, "at least one auth mode"},
		{"bad mode id", func(m *provider.Manifest) { m.AuthModes[0].ID = "Api-Key" }, "auth mode id"},
		{"duplicate mode id", func(m *provider.Manifest) {
			m.AuthModes = append(m.AuthModes, m.AuthModes[0])
		}, "duplicate auth mode id"},
		{"duplicate field name", func(m *provider.Manifest) {
			m.AuthModes[0].Fields = append(m.AuthModes[0].Fields, m.AuthModes[0].Fields[0])
		}, "duplicate field name"},
		{"bad field name", func(m *provider.Manifest) { m.AuthModes[0].Fields[0].Name = "API Key" }, "field name"},
		{"unknown field type", func(m *provider.Manifest) { m.AuthModes[0].Fields[0].Type = "blob" }, "unknown type"},
		{"select without options", func(m *provider.Manifest) {
			m.AuthModes[0].Fields = append(m.AuthModes[0].Fields, provider.Field{Name: "region", Type: "select"})
		}, "needs options"},
		{"secret on bool", func(m *provider.Manifest) {
			m.AuthModes[0].Fields[0].Type = "bool"
		}, "secret field"},
		{"mode with no fields is valid", func(m *provider.Manifest) {
			m.AuthModes = append(m.AuthModes, provider.AuthMode{ID: "none", Name: "None"})
		}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := validManifest()
			tc.mutate(&m)
			err := m.Validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("Validate = %v, want nil", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("Validate = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestManifestValidateReportsAllProblems(t *testing.T) {
	m := provider.Manifest{ID: "BAD", DocsURL: "x"}
	err := m.Validate()
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"id", "name is required", "docs_url", "capabilities", "auth mode"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

const goodYAML = `
id: demo-ai
name: Demo
capabilities: [chat, stream]
auth_modes:
  - id: api_key
    name: API key
    fields:
      - {name: api_key, label: Key, type: string, required: true, secret: true}
  - id: none
    name: None
`

func TestParseManifestStrict(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"valid yaml parses", goodYAML, false},
		{"unknown key is rejected", goodYAML + "bogus: 1\n", true},
		{"malformed yaml is rejected", "id: [unterminated", true},
		{"empty document is rejected", "", true},
		{"invalid content is rejected", "id: demo\nname: x\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := provider.ParseManifest([]byte(tc.in))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && (m.ID != "demo-ai" || len(m.AuthModes) != 2) {
				t.Fatalf("parsed %+v", m)
			}
		})
	}
}

func TestManifestModeDefaultsToFirst(t *testing.T) {
	m, err := provider.ParseManifest([]byte(goodYAML))
	if err != nil {
		t.Fatal(err)
	}
	if mode, ok := m.Mode(""); !ok || mode.ID != "api_key" {
		t.Fatalf("Mode(\"\") = %+v, %v", mode, ok)
	}
	if mode, ok := m.Mode("none"); !ok || mode.ID != "none" {
		t.Fatalf("Mode(none) = %+v, %v", mode, ok)
	}
	if _, ok := m.Mode("missing"); ok {
		t.Fatal("Mode(missing) must not be found")
	}
	if _, ok := (provider.Manifest{}).Mode(""); ok {
		t.Fatal("empty manifest has no default mode")
	}
}

func TestManifestSupports(t *testing.T) {
	m := validManifest()
	if !m.Supports(provider.CapStream) || m.Supports(provider.CapTools) {
		t.Fatalf("Supports wrong for %v", m.Capabilities)
	}
}

func TestAuthModeHasSecretField(t *testing.T) {
	m, err := provider.ParseManifest([]byte(goodYAML))
	if err != nil {
		t.Fatal(err)
	}
	if !m.AuthModes[0].HasSecretField() || m.AuthModes[1].HasSecretField() {
		t.Fatal("HasSecretField wrong")
	}
}
