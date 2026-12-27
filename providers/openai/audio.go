package openai

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/rest"
)

var (
	_ provider.Speaker     = Adapter{}
	_ provider.Transcriber = Adapter{}
	_ provider.Decider     = Adapter{}
)

// Speech streams speech from POST /audio/speech.
func (a Adapter) Speech(ctx context.Context, req *canonical.SpeechRequest) (*canonical.SpeechResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, rest.Unsupported("The request could not be encoded.")
	}
	resp, err := a.Do(ctx, "/audio/speech", "application/json", body) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	return &canonical.SpeechResponse{Audio: resp.Body}, nil
}

// Transcribe sends the audio to POST /audio/transcriptions.
func (a Adapter) Transcribe(ctx context.Context, req *canonical.TranscriptionRequest) (*canonical.TranscriptionResponse, error) {
	// Whisper states the audio length only in verbose_json; the other models
	// report it, or their tokens, in usage.
	format := "json"
	if req.Format == "verbose_json" || strings.HasPrefix(req.Model, "whisper") {
		format = "verbose_json"
	}
	fields := map[string][]string{"model": {req.Model}, "response_format": {format}}
	if req.Language != "" {
		fields["language"] = []string{req.Language}
	}
	if req.Prompt != "" {
		fields["prompt"] = []string{req.Prompt}
	}
	if req.Temperature != nil {
		fields["temperature"] = []string{*req.Temperature}
	}
	maps.Copy(fields, req.Extra)
	body, formType, err := rest.Multipart(fields, req.Filename, req.ContentType, req.Audio)
	if err != nil {
		return nil, rest.Unsupported("The audio could not be encoded.")
	}
	resp, err := a.Do(ctx, "/audio/transcriptions", formType, body) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	raw, err := rest.Read(ctx, resp)
	if err != nil {
		return nil, err
	}
	var out struct {
		Text     *string  `json:"text"`
		Language string   `json:"language"`
		Duration *float64 `json:"duration"`
		Usage    *struct {
			Type    string  `json:"type"`
			Seconds float64 `json:"seconds"`
			Input   int     `json:"input_tokens"`
			Output  int     `json:"output_tokens"`
			Total   int     `json:"total_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Text == nil {
		return nil, rest.Unreadable()
	}
	res := &canonical.TranscriptionResponse{Text: *out.Text, Language: out.Language}
	var seconds float64
	if out.Duration != nil {
		seconds = *out.Duration
	}
	if u := out.Usage; u != nil {
		if u.Type == "tokens" {
			res.Usage = &canonical.Usage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Total}
		} else if seconds == 0 {
			seconds = u.Seconds
		}
	}
	if seconds > 0 && seconds < 1e9 {
		res.DurationMillis = int64(math.Round(seconds * 1000))
	}
	if format == req.Format || (req.Format == "" && format == "json") {
		res.Body = raw
	}
	return res, nil
}

// Decide answers req's questions with POST /decisions, whose format is the
// canonical one.
func (a Adapter) Decide(ctx context.Context, req *canonical.DecisionRequest) (*canonical.DecisionResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, rest.Unsupported("The request could not be encoded.")
	}
	resp, err := a.Do(ctx, "/decisions", "application/json", body) //nolint:bodyclose // returned to the caller, or closed by rest.Read
	if err != nil {
		return nil, err
	}
	raw, err := rest.Read(ctx, resp)
	if err != nil {
		return nil, err
	}
	var out struct {
		Model   string                     `json:"model"`
		Answers []canonical.DecisionAnswer `json:"answers"`
		Usage   *struct {
			Input   int `json:"input_tokens"`
			Output  int `json:"output_tokens"`
			Total   int `json:"total_tokens"`
			Details struct {
				Cached int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Answers) != len(req.Questions) {
		return nil, rest.Unreadable()
	}
	res := &canonical.DecisionResponse{Model: out.Model, Answers: out.Answers}
	if u := out.Usage; u != nil {
		res.Usage = &canonical.Usage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Total, CachedTokens: u.Details.Cached}
	}
	return res, nil
}
