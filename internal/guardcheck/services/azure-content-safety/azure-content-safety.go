// Package azurecontentsafety checks text with Azure AI Content Safety: its text
// analysis and, for requests, Prompt Shields (WI-80).
package azurecontentsafety

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/zapway/zapway/internal/guardcheck"
)

const (
	apiVersion = "2024-09-01"
	// maxChars is the most one call takes; parts of a longer text share overlap
	// characters, so nothing hides on a cut.
	maxChars = 10_000
	overlap  = 200
)

var categories = []string{"Hate", "Sexual", "SelfHarm", "Violence"}

func init() {
	guardcheck.Register(guardcheck.Kind{
		ID: "azure-content-safety", Name: "Azure AI Content Safety", Outside: true,
		Docs: "https://learn.microsoft.com/azure/ai-services/content-safety/",
		Does: "Sends the text to your Azure AI Content Safety resource, which rates hate, sexual, self-harm and violent content, " +
			"and looks for prompt attacks in requests. Blocks what it finds.",
		Misses: "personal data and your blocklists. It cannot hide parts of a text. " +
			"Prompt Shields can flag an ordinary system prompt as an attack: record first.",
		Fields: []guardcheck.Field{
			{Name: "endpoint", Label: "Endpoint", Type: guardcheck.FieldURL, Required: true, Destination: true,
				Help: "The address of your resource, such as https://name.cognitiveservices.azure.com."},
			{Name: "severity", Label: "Block from severity", Type: guardcheck.FieldSelect, Default: "4",
				Options: []guardcheck.Option{{Value: "2", Label: "2 (strict)"}, {Value: "4", Label: "4 (medium)"}, {Value: "6", Label: "6 (only severe)"}}},
			{Name: "shield", Label: "Prompt Shields on requests", Type: guardcheck.FieldSelect, Default: "yes",
				Options: []guardcheck.Option{{Value: "yes", Label: "Yes"}, {Value: "no", Label: "No"}}},
			{Name: "api_key", Label: "Resource key", Type: guardcheck.FieldSecret, Required: true},
		},
		Receiver: func(s map[string]string) string { return guardcheck.HostOf(s["endpoint"]) },
		New:      newChecker,
	})
}

type checker struct {
	analyze, shield, key string
	severity             int
	shielded             bool
	client               *http.Client
}

func newChecker(c guardcheck.Config) (guardcheck.Checker, error) {
	u, err := guardcheck.ServiceURL(c.Env, "endpoint", c.Settings["endpoint"])
	if err != nil {
		return nil, err
	}
	call := func(op string) string {
		return u.JoinPath("contentsafety", op).String() + "?api-version=" + apiVersion
	}
	a := &checker{analyze: call("text:analyze"), shield: call("text:shieldPrompt"), key: c.Secrets["api_key"],
		severity: 4, shielded: c.Settings["shield"] != "no", client: c.Env.HTTP}
	if v := c.Settings["severity"]; v != "" {
		if a.severity, err = strconv.Atoi(v); err != nil || a.severity != 2 && a.severity != 4 && a.severity != 6 {
			return nil, errors.New("severity must be 2, 4 or 6")
		}
	}
	if a.key == "" {
		return nil, errors.New("api_key is required")
	}
	return a, nil
}

// split cuts text into parts of at most maxChars code points.
func split(text string) []string {
	runes := []rune(text)
	var out []string
	for len(runes) > maxChars {
		out = append(out, string(runes[:maxChars]))
		runes = runes[maxChars-overlap:]
	}
	return append(out, string(runes))
}

// Check implements guardcheck.Checker.
func (a *checker) Check(ctx context.Context, r guardcheck.Request) (guardcheck.Verdict, error) {
	var parts []string
	for _, t := range r.Texts {
		parts = append(parts, split(t)...)
	}
	v, err := guardcheck.PerText(ctx, parts, a.harmful)
	if !a.shielded || r.Direction != guardcheck.DirRequest || v.Action == guardcheck.Block {
		return v, err
	}
	s, serr := guardcheck.PerText(ctx, parts, a.attack)
	if s.Action == guardcheck.Block || err == nil {
		return s, serr
	}
	return v, err
}

func (a *checker) call(ctx context.Context, url string, body any) ([]byte, error) {
	req, _, err := guardcheck.NewJSONRequest(ctx, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Ocp-Apim-Subscription-Key", a.key)
	return guardcheck.Send(a.client, req)
}

func verdict(blocked bool) (guardcheck.Verdict, error) {
	if blocked {
		return guardcheck.Verdict{Action: guardcheck.Block}, nil
	}
	return guardcheck.Verdict{Action: guardcheck.Allow}, nil
}

func (a *checker) harmful(ctx context.Context, text string) (guardcheck.Verdict, error) {
	raw, err := a.call(ctx, a.analyze, map[string]any{"text": text, "categories": categories, "outputType": "FourSeverityLevels"})
	if err != nil {
		return guardcheck.Verdict{}, err
	}
	var reply struct {
		Analysis []struct {
			Category string `json:"category"`
			Severity *int   `json:"severity"`
		} `json:"categoriesAnalysis"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	var rated []string
	blocked := false
	for _, c := range reply.Analysis {
		if c.Severity == nil {
			return guardcheck.Verdict{}, guardcheck.FailAnswer
		}
		rated = append(rated, c.Category)
		blocked = blocked || *c.Severity >= a.severity
	}
	// Every category asked for is rated, unless one already blocks.
	if !blocked && slices.ContainsFunc(categories, func(c string) bool { return !slices.Contains(rated, c) }) {
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	return verdict(blocked)
}

func (a *checker) attack(ctx context.Context, text string) (guardcheck.Verdict, error) {
	raw, err := a.call(ctx, a.shield, map[string]any{"userPrompt": text, "documents": []string{}})
	if err != nil {
		return guardcheck.Verdict{}, err
	}
	var reply struct {
		Prompt struct {
			Detected *bool `json:"attackDetected"`
		} `json:"userPromptAnalysis"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Prompt.Detected == nil {
		return guardcheck.Verdict{}, guardcheck.FailAnswer
	}
	return verdict(*reply.Prompt.Detected)
}
