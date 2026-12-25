package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/zapway/zapway/pkg/provider"
)

const (
	defaultVersion   = "2023-06-01"
	defaultMaxTokens = 4096
)

// settings are the effective non-secret settings of one provider instance.
type settings struct {
	Version          string
	Beta             string
	DefaultMaxTokens int
}

// parseSettings decodes raw strictly against the non-secret fields of mode.
// Every key must name such a field and its value must fit the field type. Any
// violation wraps provider.ErrInvalidConfig.
func parseSettings(mode provider.AuthMode, raw json.RawMessage) (settings, error) {
	s := settings{Version: defaultVersion, DefaultMaxTokens: defaultMaxTokens}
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
		switch f := mode.Fields[idx]; f.Type {
		case "string":
			var str string
			if err := json.Unmarshal(val, &str); err != nil {
				return s, fmt.Errorf("init: setting %q must be a string: %w", key, provider.ErrInvalidConfig)
			}
			switch key {
			case "anthropic_version":
				if str != "" {
					s.Version = str
				}
			case "anthropic_beta":
				s.Beta = str
			}
		case "int":
			n, err := parseInt(val)
			if err != nil || n < 1 {
				return s, fmt.Errorf("init: setting %q must be an integer of at least 1: %w", key, provider.ErrInvalidConfig)
			}
			if key == "default_max_tokens" {
				s.DefaultMaxTokens = n
			}
		default:
			return s, fmt.Errorf("init: setting %q has unsupported type %q: %w", key, f.Type, provider.ErrInvalidConfig)
		}
	}
	return s, nil
}

// parseInt accepts a JSON number or a numeric string (the admin form may send either).
func parseInt(raw json.RawMessage) (int, error) {
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil {
		return 0, err
	}
	return strconv.Atoi(str)
}
