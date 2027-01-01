// Package openaimoderation checks text with the OpenAI Moderation API (WI-80).
package openaimoderation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/zapway/zapway/internal/guardcheck"
)

const (
	defaultURL   = "https://api.openai.com/v1"
	defaultModel = "omni-moderation-latest"
)

var categoryPattern = regexp.MustCompile(`^[a-z/-]+$`)

func init() {
	guardcheck.Register(guardcheck.Kind{
		ID: "openai-moderation", Name: "OpenAI Moderation", Outside: true,
		Docs:   "https://platform.openai.com/docs/guides/moderation",
		Does:   "Sends the text to OpenAI, or the address you set, which flags harmful content. Flagged text is blocked.",
		Misses: "personal data, secrets and prompt attacks, which are not moderation categories. It cannot hide parts of a text.",
		Fields: []guardcheck.Field{
			{Name: "base_url", Label: "API address", Type: guardcheck.FieldURL, Destination: true, Default: defaultURL,
				Help: "/moderations is added."},
			{Name: "model", Label: "Moderation model", Type: guardcheck.FieldText, Default: defaultModel},
			{Name: "categories", Label: "Categories", Type: guardcheck.FieldText,
				Help: "Comma separated, such as violence, self-harm/intent. Empty blocks whatever is flagged."},
			{Name: "api_key", Label: "API key", Type: guardcheck.FieldSecret, Required: true},
		},
		Receiver: func(s map[string]string) string { return guardcheck.HostOf(orElse(s["base_url"], defaultURL)) },
		New:      newChecker,
	})
}

func orElse(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

type checker struct {
	url, key, model string
	categories      []string
	client          *http.Client
}

func newChecker(c guardcheck.Config) (guardcheck.Checker, error) {
	u, err := guardcheck.ServiceURL(c.Env, "base_url", orElse(c.Settings["base_url"], defaultURL))
	if err != nil {
		return nil, err
	}
	o := &checker{url: u.JoinPath("moderations").String(), key: c.Secrets["api_key"], client: c.Env.HTTP,
		model: orElse(c.Settings["model"], defaultModel), categories: guardcheck.List(c.Settings["categories"])}
	if o.key == "" {
		return nil, errors.New("api_key is required")
	}
	for _, name := range o.categories {
		if !categoryPattern.MatchString(name) {
			return nil, errors.New("categories must be moderation category names")
		}
	}
	return o, nil
}

// Check implements guardcheck.Checker. The docs do not promise a result for
// each input, so any flagged result blocks.
func (o *checker) Check(ctx context.Context, r guardcheck.Request) (guardcheck.Verdict, error) {
	var none guardcheck.Verdict
	req, _, err := guardcheck.NewJSONRequest(ctx, o.url, map[string]any{"model": o.model, "input": r.Texts})
	if err != nil {
		return none, err
	}
	req.Header.Set("Authorization", "Bearer "+o.key)
	raw, err := guardcheck.Send(o.client, req)
	if err != nil {
		return none, err
	}
	var reply struct {
		Results []struct {
			Flagged    *bool           `json:"flagged"`
			Categories map[string]bool `json:"categories"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &reply) != nil || len(reply.Results) == 0 {
		return none, guardcheck.FailAnswer
	}
	blocked := false
	for _, res := range reply.Results {
		if res.Flagged == nil {
			return none, guardcheck.FailAnswer
		}
		if len(o.categories) == 0 {
			blocked = blocked || *res.Flagged
		}
		for _, name := range o.categories {
			hit, ok := res.Categories[name]
			if !ok {
				return none, guardcheck.FailAnswer
			}
			blocked = blocked || hit
		}
	}
	if blocked {
		return guardcheck.Verdict{Action: guardcheck.Block}, nil
	}
	return guardcheck.Verdict{Action: guardcheck.Allow}, nil
}
