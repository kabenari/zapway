package openaicompat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/zapway/zapway/pkg/provider"
)

// settings are the effective non-secret settings of one provider instance.
type settings struct {
	MaxTokensParam TokenParam
	StreamUsage    bool
	Organization   string
	Project        string
}

// parseSettings decodes raw strictly against the non-secret fields of mode.
// Every key must name such a field and its value must fit the field type. Any
// violation wraps provider.ErrInvalidConfig.
func parseSettings(mode provider.AuthMode, raw json.RawMessage, defaultParam TokenParam) (settings, error) {
	s := settings{MaxTokensParam: defaultParam, StreamUsage: true}
	if s.MaxTokensParam == "" {
		s.MaxTokensParam = ParamMaxTokens
	}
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
		case "bool":
			var b bool
			if err := json.Unmarshal(val, &b); err != nil {
				return s, fmt.Errorf("init: setting %q must be a JSON bool: %w", key, provider.ErrInvalidConfig)
			}
			if key == "stream_usage" {
				s.StreamUsage = b
			}
		case "select", "string", "text":
			var str string
			if err := json.Unmarshal(val, &str); err != nil {
				return s, fmt.Errorf("init: setting %q must be a string: %w", key, provider.ErrInvalidConfig)
			}
			if f.Type == "select" && !slices.Contains(f.Options, str) {
				return s, fmt.Errorf("init: setting %q has a value outside its options: %w", key, provider.ErrInvalidConfig)
			}
			switch key {
			case "max_tokens_param":
				s.MaxTokensParam = TokenParam(str)
			case "organization":
				s.Organization = str
			case "project":
				s.Project = str
			}
		default:
			return s, fmt.Errorf("init: setting %q has unsupported type %q: %w", key, f.Type, provider.ErrInvalidConfig)
		}
	}
	return s, nil
}
