package canonical

import (
	"encoding/json"
	"io"
)

// SpeechRequest is a text-to-speech request in OpenAI's shape.
type SpeechRequest struct {
	Model string `json:"model"`
	Input string `json:"input"`
	// Voice is a voice name, or {"id": "..."} for a custom voice.
	Voice json.RawMessage `json:"voice,omitempty"`
	// Format is mp3 (the default), opus, aac, flac, wav or pcm.
	Format       string   `json:"response_format,omitempty"`
	Speed        *float64 `json:"speed,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
}

// VoiceName returns the voice as a name; "" when it is unset or an object.
func (r *SpeechRequest) VoiceName() string {
	var s string
	_ = json.Unmarshal(r.Voice, &s)
	return s
}

// SpeechResponse is the audio of one speech request, read as it arrives. The
// caller closes Audio.
type SpeechResponse struct {
	// Audio is the raw audio.
	Audio io.ReadCloser
	// Warning names a part of the request the provider takes another way, for
	// example "voice_ignored"; "" for none.
	Warning string
}

// TranscriptionRequest is a speech-to-text request. Audio is held in memory
// for the life of the request and never stored.
type TranscriptionRequest struct {
	Model       string  `json:"model"`
	Audio       []byte  `json:"audio"`
	Filename    string  `json:"filename,omitempty"`
	ContentType string  `json:"content_type,omitempty"`
	Language    string  `json:"language,omitempty"`
	Prompt      string  `json:"prompt,omitempty"`
	Format      string  `json:"response_format,omitempty"` // "json", "text" or "verbose_json"
	Temperature *string `json:"temperature,omitempty"`
	// Extra are further OpenAI form fields, such as "timestamp_granularities[]".
	// A provider that cannot honour one refuses the request.
	Extra map[string][]string `json:"extra,omitempty"`
}

// TranscriptionResponse is the transcript of one request.
type TranscriptionResponse struct {
	Text     string `json:"text"`
	Language string `json:"language,omitempty"`
	// DurationMillis is the audio length the provider reported; 0 when it
	// reported none.
	DurationMillis int64 `json:"duration_millis,omitempty"`
	// Usage is set by providers that bill by token.
	Usage *Usage `json:"usage,omitempty"`
	// Body is the provider's JSON reply when it is already in the requested
	// format; nil when the host must render one.
	Body []byte `json:"-"`
}
