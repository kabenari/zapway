package openaicompat

import (
	"encoding/json"
	"testing"
)

func TestSettingsDefaultsAndOverrides(t *testing.T) {
	mode, _ := genericManifest().Mode("api_key")
	tests := []struct {
		name string
		raw  string
		def  TokenParam
		want settings
	}{
		{"none given", ``, "", settings{MaxTokensParam: ParamMaxTokens, StreamUsage: true}},
		{"null", `null`, "", settings{MaxTokensParam: ParamMaxTokens, StreamUsage: true}},
		{"type default applies", `{}`, ParamMaxCompletionTokens, settings{MaxTokensParam: ParamMaxCompletionTokens, StreamUsage: true}},
		{"setting overrides type default", `{"max_tokens_param":"max_tokens"}`, ParamMaxCompletionTokens, settings{MaxTokensParam: ParamMaxTokens, StreamUsage: true}},
		{"stream_usage off", `{"stream_usage":false}`, "", settings{MaxTokensParam: ParamMaxTokens, StreamUsage: false}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSettings(mode, json.RawMessage(tc.raw), tc.def)
			if err != nil || got != tc.want {
				t.Errorf("got %+v err=%v, want %+v", got, err, tc.want)
			}
		})
	}
}
