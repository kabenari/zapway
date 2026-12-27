// Package deepgram is the Deepgram provider: speech to text (/v1/listen) and
// text to speech (/v1/speak). It has no chat models. For speech the voice is
// part of the model name (for example aura-2-thalia-en).
package deepgram

import (
	"context"
	_ "embed" // manifest.yaml
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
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
		panic("deepgram: embedded manifest is invalid: " + err.Error())
	}
	return m
})

func init() { provider.Register(New) }

// outputFormats maps OpenAI's response_format to Deepgram's query. OpenAI's
// pcm is 24 kHz 16-bit mono.
var outputFormats = map[string]map[string]string{
	"":     {"encoding": "mp3"},
	"mp3":  {"encoding": "mp3"},
	"opus": {"encoding": "opus", "container": "ogg"},
	"aac":  {"encoding": "aac"},
	"flac": {"encoding": "flac"},
	"wav":  {"encoding": "linear16", "container": "wav", "sample_rate": "24000"},
	"pcm":  {"encoding": "linear16", "container": "none", "sample_rate": "24000"},
}

// Adapter implements provider.Speaker and provider.Transcriber.
type Adapter struct{ client *rest.Client }

var (
	_ provider.Speaker     = (*Adapter)(nil)
	_ provider.Transcriber = (*Adapter)(nil)
)

// New returns an unconfigured Deepgram adapter. It is a provider.Factory.
func New() provider.Provider { return &Adapter{} }

// Manifest returns the Deepgram manifest.
func (a *Adapter) Manifest() provider.Manifest { return manifest() }

// Init configures the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	c, _, err := rest.New(cfg, manifest(), creds, func(h http.Header, secret string) { h.Set("Authorization", "Token "+secret) }, mapError)
	if err != nil {
		return err
	}
	a.client = c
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

// mapError reads {"err_code","err_msg"} or {"category","message"}.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	var e struct {
		ErrCode  string `json:"err_code"`
		ErrMsg   string `json:"err_msg"`
		Category string `json:"category"`
		Message  string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil {
		if e.ErrMsg != "" {
			return gwerr.FromStatus(resp.StatusCode, resp.Header, e.ErrCode, e.ErrMsg)
		}
		if e.Message != "" {
			return gwerr.FromStatus(resp.StatusCode, resp.Header, e.Category, e.Message)
		}
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, "", rest.Unparseable)
}

// Speech streams speech for req. The voice comes from the model name, so
// req.Voice is not sent and
// the reply carries a warning.
func (a *Adapter) Speech(ctx context.Context, req *canonical.SpeechRequest) (*canonical.SpeechResponse, error) {
	format, ok := outputFormats[req.Format]
	if !ok {
		return nil, rest.Unsupported("This provider does not support that response format.")
	}
	if req.Instructions != "" {
		return nil, rest.Unsupported("This provider does not support 'instructions'.")
	}
	q := url.Values{"model": {req.Model}}
	for k, v := range format {
		q.Set(k, v)
	}
	if req.Speed != nil {
		q.Set("speed", strconv.FormatFloat(*req.Speed, 'f', -1, 64))
	}
	body, err := json.Marshal(map[string]string{"text": req.Input})
	if err != nil {
		return nil, rest.Unsupported("The request could not be encoded.")
	}
	resp, err := a.client.Post(ctx, "/v1/speak?"+q.Encode(), "application/json", body) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	out := &canonical.SpeechResponse{Audio: resp.Body}
	if len(req.Voice) > 0 {
		out.Warning = "voice_ignored"
	}
	return out, nil
}

// Transcribe turns req.Audio into text.
func (a *Adapter) Transcribe(ctx context.Context, req *canonical.TranscriptionRequest) (*canonical.TranscriptionResponse, error) {
	if req.Prompt != "" || req.Temperature != nil || len(req.Extra) > 0 {
		return nil, rest.Unsupported("This provider accepts only 'file', 'model', 'language' and 'response_format'.")
	}
	q := url.Values{"model": {req.Model}, "smart_format": {"true"}}
	if req.Language != "" {
		q.Set("language", req.Language)
	} else {
		q.Set("detect_language", "true") // OpenAI detects the language too
	}
	contentType := req.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	resp, err := a.client.Post(ctx, "/v1/listen?"+q.Encode(), contentType, req.Audio) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	raw, err := rest.Read(ctx, resp)
	if err != nil {
		return nil, err
	}
	var out struct {
		Metadata struct {
			Duration float64 `json:"duration"`
		} `json:"metadata"`
		Results struct {
			Channels []struct {
				DetectedLanguage string `json:"detected_language"`
				Alternatives     []struct {
					Transcript string `json:"transcript"`
				} `json:"alternatives"`
			} `json:"channels"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Results.Channels) == 0 || len(out.Results.Channels[0].Alternatives) == 0 {
		return nil, rest.Unreadable()
	}
	ch := out.Results.Channels[0]
	res := &canonical.TranscriptionResponse{Text: ch.Alternatives[0].Transcript, Language: ch.DetectedLanguage}
	if d := out.Metadata.Duration; d > 0 && d < 1e9 {
		res.DurationMillis = int64(math.Round(d * 1000))
	}
	return res, nil
}
