package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/zapway/zapway/pkg/provider"
)

const defaultAPIVersion = "v1beta"

// settings are the effective non-secret settings of one provider instance.
type settings struct {
	APIVersion string
}

// parseSettings decodes raw strictly against the non-secret fields of mode.
// Every key must name such a field and its value must fit the field type. Any
// violation wraps provider.ErrInvalidConfig.
func parseSettings(mode provider.AuthMode, raw json.RawMessage) (settings, error) {
	s := settings{APIVersion: defaultAPIVersion}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return s, nil
	}
	var kv map[string]json.RawMessage
	if err := json.Unmarshal(raw, &kv); err != nil {
		return s, fmt.Errorf("init: settings must be a JSON object: %w", provider.ErrInvalidConfig)
	}
	for key, val := range kv {
		idx := slices.IndexFunc(mode.Fields, func(f provider.Field) bool { return f.Name == key && !f.Secret })
		if idx < 0 {
			return s, fmt.Errorf("init: unknown setting %q for auth mode %q: %w", key, mode.ID, provider.ErrInvalidConfig)
		}
		f := mode.Fields[idx]
		switch f.Type {
		case "select", "string":
			var str string
			if err := json.Unmarshal(val, &str); err != nil {
				return s, fmt.Errorf("init: setting %q must be a string: %w", key, provider.ErrInvalidConfig)
			}
			if f.Type == "select" && !slices.Contains(f.Options, str) {
				return s, fmt.Errorf("init: setting %q has a value outside its options: %w", key, provider.ErrInvalidConfig)
			}
			if key == "api_version" {
				s.APIVersion = str
			}
		default:
			return s, fmt.Errorf("init: setting %q has unsupported type %q: %w", key, f.Type, provider.ErrInvalidConfig)
		}
	}
	return s, nil
}
