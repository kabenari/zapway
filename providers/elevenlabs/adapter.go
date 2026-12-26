// Package elevenlabs is the ElevenLabs provider: text to speech
// (/v1/text-to-speech/{voice_id}/stream) and speech to text
// (/v1/speech-to-text). It has no chat models.
package elevenlabs

import (
	"context"
	_ "embed" // manifest.yaml
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/rest"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic("elevenlabs: embedded manifest is invalid: " + err.Error())
	}
	return m
})

func init() { provider.Register(New) }

// openAIVoices are the built-in OpenAI voice names, replaced by the default
// voice so that a client only has to change the model name.
var openAIVoices = []string{"alloy", "ash", "ballad", "coral", "echo", "fable", "onyx", "nova", "sage", "shimmer", "verse", "marin", "cedar"}

var voiceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// outputFormats maps OpenAI's response_format to ElevenLabs' output_format.
var outputFormats = map[string]string{"": "mp3_44100_128", "mp3": "mp3_44100_128", "opus": "opus_48000_64", "pcm": "pcm_24000"}

// Adapter implements provider.Speaker and provider.Transcriber.
type Adapter struct {
	client       *rest.Client
	defaultVoice string
}

var (
	_ provider.Speaker     = (*Adapter)(nil)
	_ provider.Transcriber = (*Adapter)(nil)
)

// New returns an unconfigured ElevenLabs adapter. It is a provider.Factory.
func New() provider.Provider { return &Adapter{} }

// Manifest returns the ElevenLabs manifest.
func (a *Adapter) Manifest() provider.Manifest { return manifest() }

// Init configures the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	c, settings, err := rest.New(cfg, manifest(), creds, func(h http.Header, secret string) { h.Set("xi-api-key", secret) }, mapError)
	if err != nil {
		return err
	}
	a.client, a.defaultVoice = c, settings["default_voice"]
	return nil
}

// ListModels is not supported.
func (a *Adapter) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, provider.ErrNotSupported
}

// Chat is not supported.
func (a *Adapter) Chat(context.Context, *canonical.ChatRequest) (*canonical.ChatResponse, error) {
	return nil, provider.ErrNotSupported
}

// ChatStream is not supported.
func (a *Adapter) ChatStream(context.Context, *canonical.ChatRequest) (canonical.Stream, error) {
	return nil, provider.ErrNotSupported
}

// MapError normalises a non-2xx reply.
func (a *Adapter) MapError(resp *http.Response, body []byte) *gwerr.Error {
	return mapError(resp, body)
}

// mapError reads {"detail":{"status","message"}}; the status decides the kind.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	var e struct {
		Detail struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"detail"`
	}
	if json.Unmarshal(body, &e) != nil || e.Detail.Message == "" {
		return gwerr.FromStatus(resp.StatusCode, resp.Header, "", rest.Unparseable)
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, e.Detail.Status, e.Detail.Message)
}

// Speech streams speech for req.
func (a *Adapter) Speech(ctx context.Context, req *canonical.SpeechRequest) (*canonical.SpeechResponse, error) {
	format, ok := outputFormats[req.Format]
	if !ok {
		return nil, rest.Unsupported("This provider supports the response formats mp3, opus and pcm.")
	}
	if req.Instructions != "" {
		return nil, rest.Unsupported("This provider does not support 'instructions'.")
	}
	voice := req.VoiceName()
	if voice == "" || slices.Contains(openAIVoices, voice) {
		voice = a.defaultVoice
	}
	if !voiceID.MatchString(voice) {
		return nil, rest.Unsupported("'voice' must be an ElevenLabs voice ID, or the provider needs a default voice ID.")
	}
	body := map[string]any{"text": req.Input, "model_id": req.Model}
	if req.Speed != nil {
		body["voice_settings"] = map[string]any{"speed": *req.Speed}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, rest.Unsupported("The request could not be encoded.")
	}
	resp, err := a.client.Post(ctx, "/v1/text-to-speech/"+url.PathEscape(voice)+"/stream?output_format="+format, "application/json", raw) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	return &canonical.SpeechResponse{Audio: resp.Body}, nil
}

// Transcribe turns req.Audio into text.
func (a *Adapter) Transcribe(ctx context.Context, req *canonical.TranscriptionRequest) (*canonical.TranscriptionResponse, error) {
	if req.Prompt != "" || req.Temperature != nil || len(req.Extra) > 0 {
		return nil, rest.Unsupported("This provider accepts only 'file', 'model', 'language' and 'response_format'.")
	}
	fields := map[string][]string{"model_id": {req.Model}, "tag_audio_events": {"false"}}
	if req.Language != "" {
		fields["language_code"] = []string{req.Language}
	}
	body, formType, err := rest.Multipart(fields, req.Filename, req.ContentType, req.Audio)
	if err != nil {
		return nil, rest.Unsupported("The audio could not be encoded.")
	}
	resp, err := a.client.Post(ctx, "/v1/speech-to-text", formType, body) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	raw, err := rest.Read(ctx, resp)
	if err != nil {
		return nil, err
	}
	var out struct {
		Text     *string  `json:"text"`
		Language string   `json:"language_code"`
		Duration *float64 `json:"audio_duration_secs"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Text == nil {
		return nil, rest.Unreadable()
	}
	res := &canonical.TranscriptionResponse{Text: *out.Text, Language: out.Language}
	if out.Duration != nil && *out.Duration > 0 && *out.Duration < 1e9 {
		res.DurationMillis = int64(math.Round(*out.Duration * 1000))
	}
	return res, nil
}
