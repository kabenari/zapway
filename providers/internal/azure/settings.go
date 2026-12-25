package azure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"

	"github.com/zapway/zapway/pkg/provider"
)

// Key-header values for the azure-foundry "key_header" setting.
const (
	keyHeaderAPIKey = "api-key"
	keyHeaderBearer = "bearer"
)

// azureKeys are the settings this package owns. Every other key is left to
// openaicompat, which rejects the unknown ones.
var azureKeys = []string{"api_version", "key_header", "cloud", "tenant_id", "client_id"}

// settings are the effective Azure-owned settings of one provider instance.
type settings struct {
	APIVersion string
	KeyHeader  string // keyHeaderAPIKey or keyHeaderBearer
	Cloud      string // public, usgov or china
	TenantID   string
	ClientID   string
}

// cloudInfo is the authority host and token scope of one Azure cloud. The
// choice is a closed set so a client secret can never go to an arbitrary host.
type cloudInfo struct {
	Config cloud.Configuration
	Scope  string
}

var clouds = map[string]cloudInfo{
	"public": {Config: cloud.AzurePublic, Scope: "https://cognitiveservices.azure.com/.default"},
	"usgov":  {Config: cloud.AzureGovernment, Scope: "https://cognitiveservices.azure.us/.default"},
	"china":  {Config: cloud.AzureChina, Scope: "https://cognitiveservices.azure.cn/.default"},
}

// parseSettings extracts and validates the Azure-owned keys of raw against the
// non-secret fields of mode. It returns the settings and the remaining raw
// settings (without the Azure keys) for openaicompat to validate. Every
// violation wraps provider.ErrInvalidConfig.
func parseSettings(spec Spec, mode provider.AuthMode, raw json.RawMessage) (settings, json.RawMessage, error) {
	s := settings{APIVersion: spec.DefaultAPIVersion, KeyHeader: spec.DefaultKeyHeader, Cloud: "public"}
	if s.KeyHeader == "" {
		s.KeyHeader = keyHeaderAPIKey
	}
	kv := map[string]json.RawMessage{}
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if err := json.Unmarshal(raw, &kv); err != nil {
			return s, nil, fmt.Errorf("init: settings must be a JSON object: %w", provider.ErrInvalidConfig)
		}
	}
	for _, key := range azureKeys {
		val, present := kv[key]
		if !present {
			continue
		}
		delete(kv, key)
		idx := slices.IndexFunc(mode.Fields, func(f provider.Field) bool { return f.Name == key && !f.Secret })
		if idx < 0 {
			return s, nil, fmt.Errorf("init: unknown setting %q for auth mode %q: %w", key, mode.ID, provider.ErrInvalidConfig)
		}
		f := mode.Fields[idx]
		var str string
		if err := json.Unmarshal(val, &str); err != nil {
			return s, nil, fmt.Errorf("init: setting %q must be a string: %w", key, provider.ErrInvalidConfig)
		}
		if f.Type == "select" && !slices.Contains(f.Options, str) {
			return s, nil, fmt.Errorf("init: setting %q has a value outside its options: %w", key, provider.ErrInvalidConfig)
		}
		switch key {
		case "api_version":
			s.APIVersion = str
		case "key_header":
			s.KeyHeader = str
		case "cloud":
			s.Cloud = str
		case "tenant_id":
			s.TenantID = str
		case "client_id":
			s.ClientID = str
		}
	}
	if _, ok := clouds[s.Cloud]; !ok {
		return s, nil, fmt.Errorf("init: unknown cloud %q: %w", s.Cloud, provider.ErrInvalidConfig)
	}
	for _, f := range mode.Fields {
		if !f.Required || f.Secret {
			continue
		}
		if (f.Name == "tenant_id" && s.TenantID == "") || (f.Name == "client_id" && s.ClientID == "") {
			return s, nil, fmt.Errorf("init: setting %q is required for auth mode %q: %w", f.Name, mode.ID, provider.ErrInvalidConfig)
		}
	}
	rest, err := json.Marshal(kv)
	if err != nil {
		return s, nil, fmt.Errorf("init: settings: %w", provider.ErrInvalidConfig)
	}
	return s, rest, nil
}
