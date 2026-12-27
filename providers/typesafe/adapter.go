// Package typesafe is the TypeSafe provider: decision models through
// POST /v1/systemone. It has no chat models. Text input only: images need a
// preview header that is not sent.
package typesafe

import (
	"context"
	_ "embed" // manifest.yaml
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/rest"
	"github.com/zapway/zapway/providers/internal/systemone"
)

//go:embed manifest.yaml
var manifestYAML []byte

var manifest = sync.OnceValue(func() provider.Manifest {
	m, err := provider.ParseManifest(manifestYAML)
	if err != nil {
		panic("typesafe: embedded manifest is invalid: " + err.Error())
	}
	return m
})

func init() { provider.Register(New) }

// Adapter implements provider.Decider.
type Adapter struct{ client *rest.Client }

var _ provider.Decider = (*Adapter)(nil)

// New returns an unconfigured TypeSafe adapter. It is a provider.Factory.
func New() provider.Provider { return &Adapter{} }

// Manifest returns the TypeSafe manifest.
func (a *Adapter) Manifest() provider.Manifest { return manifest() }

// Init configures the adapter. It makes no network call.
func (a *Adapter) Init(cfg provider.Config, creds provider.CredentialPool) error {
	c, _, err := rest.New(cfg, manifest(), creds, func(h http.Header, secret string) { h.Set("Authorization", "Bearer "+secret) }, mapError)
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

// mapError reads {"detail": string} or {"detail": [{"msg": ...}]}. The echoed
// "input" of a validation error is never copied.
func mapError(resp *http.Response, body []byte) *gwerr.Error {
	var e struct {
		Detail json.RawMessage `json:"detail"`
	}
	msg := rest.Unparseable
	if json.Unmarshal(body, &e) == nil && e.Detail != nil {
		var s string
		var list []struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal(e.Detail, &s) == nil && s != "" {
			msg = s
		} else if json.Unmarshal(e.Detail, &list) == nil && len(list) > 0 && list[0].Msg != "" {
			msg = list[0].Msg
		}
	}
	return gwerr.FromStatus(resp.StatusCode, resp.Header, "", msg)
}

// Decide answers req's questions.
func (a *Adapter) Decide(ctx context.Context, req *canonical.DecisionRequest) (*canonical.DecisionResponse, error) {
	if err := systemone.Check(req); err != nil {
		return nil, err
	}
	parts, err := systemone.Input(req.Input)
	if err != nil {
		return nil, err
	}
	texts := make([]string, len(parts))
	for i, p := range parts {
		if p.Type != "input_text" {
			return nil, rest.Unsupported("This provider accepts text input only.")
		}
		texts[i] = p.Text
	}
	questions, err := systemone.Questions(req)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"model": req.Model, "state": strings.Join(texts, "\n"), "questions": questions})
	if err != nil {
		return nil, rest.Unsupported("The request could not be encoded.")
	}
	resp, err := a.client.Post(ctx, "/v1/systemone", "application/json", body) //nolint:bodyclose // closed by rest.Read
	if err != nil {
		return nil, err
	}
	raw, err := rest.Read(ctx, resp)
	if err != nil {
		return nil, err
	}
	var out struct {
		Model   string                      `json:"model"`
		Answers map[string]systemone.Answer `json:"answers"`
		Usage   *struct {
			Input  int `json:"input_tokens"`
			Output int `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return nil, rest.Unreadable()
	}
	answers, err := systemone.Answers(req, out.Answers)
	if err != nil {
		return nil, err
	}
	res := &canonical.DecisionResponse{Model: out.Model, Answers: answers}
	if u := out.Usage; u != nil {
		res.Usage = &canonical.Usage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Input + u.Output}
	}
	return res, nil
}
