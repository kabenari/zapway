// Package lakera checks text with Lakera Guard (WI-80).
package lakera

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/guardcheck"
)

const (
	actionBlock = "block"
	actionHide  = "hide"
)

var (
	// hosts are the only places the text can go.
	hosts = map[string]string{
		"global": "api.lakera.ai", "eu": "eu.api.lakera.ai", "us": "us.api.lakera.ai",
		"ap-southeast-1": "ap-southeast-1.api.lakera.ai",
	}
	projectPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	notLabel       = regexp.MustCompile(`[^A-Z0-9]+`)
)

func init() {
	guardcheck.Register(guardcheck.Kind{
		ID: "lakera", Name: "Lakera Guard", Outside: true, CanHide: true,
		Docs: "https://docs.lakera.ai/docs/api/guard",
		Does: "Sends the text to Lakera, which looks for prompt attacks, personal data and harmful content as your project's policy says.",
		Misses: "what the project's policy does not screen. A project set to only detect never flags anything here. " +
			"Record only keeps that it was flagged, not why.",
		Fields: []guardcheck.Field{
			{Name: "region", Label: "Region", Type: guardcheck.FieldSelect, Destination: true, Default: "global",
				Options: []guardcheck.Option{{Value: "global", Label: "Global"}, {Value: "eu", Label: "Europe"},
					{Value: "us", Label: "United States"}, {Value: "ap-southeast-1", Label: "Asia Pacific (Singapore)"}}},
			{Name: "project_id", Label: "Project ID", Type: guardcheck.FieldText, Help: "Optional. The project's policy is used; else Lakera's default."},
			{Name: "action", Label: "When flagged", Type: guardcheck.FieldSelect, Default: actionBlock,
				Help:    "Hiding works when Lakera says where every finding is; otherwise the text is blocked.",
				Options: []guardcheck.Option{{Value: actionBlock, Label: "Block the text"}, {Value: actionHide, Label: "Hide what it locates"}}},
			{Name: "api_key", Label: "API key", Type: guardcheck.FieldSecret, Required: true},
		},
		Receiver: func(s map[string]string) string { return "Lakera Guard (" + hosts[region(s)] + ")" },
		New:      newChecker,
	})
}

func region(s map[string]string) string {
	if s["region"] == "" {
		return "global"
	}
	return s["region"]
}

type checker struct {
	url, key, project string
	hide              bool
	client            *http.Client
}

func newChecker(c guardcheck.Config) (guardcheck.Checker, error) {
	host, ok := hosts[region(c.Settings)]
	l := &checker{url: "https://" + host + "/v2/guard", key: c.Secrets["api_key"], project: c.Settings["project_id"],
		hide: c.Settings["action"] == actionHide, client: c.Env.HTTP}
	switch {
	case !ok:
		return nil, errors.New("region must be global, eu, us or ap-southeast-1")
	case l.project != "" && !projectPattern.MatchString(l.project):
		return nil, errors.New("project_id must be letters, digits, dashes and underscores")
	case l.key == "":
		return nil, errors.New("api_key is required")
	}
	return l, nil
}

// Check implements guardcheck.Checker. Only the last message of each role is
// screened, so each text is its own call.
func (l *checker) Check(ctx context.Context, r guardcheck.Request) (guardcheck.Verdict, error) {
	role := "user"
	if r.Direction == guardcheck.DirReply {
		role = "assistant"
	}
	return guardcheck.PerText(ctx, r.Texts, func(ctx context.Context, text string) (guardcheck.Verdict, error) {
		return l.screen(ctx, role, text)
	})
}

type match struct {
	Start    *int     `json:"start"`
	End      *int     `json:"end"`
	Text     string   `json:"text"`
	Detector string   `json:"detector_type"`
	Labels   []string `json:"labels"`
}

type reply struct {
	Flagged   *bool   `json:"flagged"`
	Payload   []match `json:"payload"`
	Breakdown []struct {
		Detector string `json:"detector_type"`
		Detected bool   `json:"detected"`
	} `json:"breakdown"`
}

func (l *checker) screen(ctx context.Context, role, text string) (guardcheck.Verdict, error) {
	var none guardcheck.Verdict
	body := map[string]any{"messages": []map[string]string{{"role": role, "content": text}}, "payload": true, "breakdown": true}
	if l.project != "" {
		body["project_id"] = l.project
	}
	req, _, err := guardcheck.NewJSONRequest(ctx, l.url, body)
	if err != nil {
		return none, err
	}
	req.Header.Set("Authorization", "Bearer "+l.key)
	raw, err := guardcheck.Send(l.client, req)
	if err != nil {
		return none, err
	}
	var got reply
	if json.Unmarshal(raw, &got) != nil || got.Flagged == nil {
		return none, guardcheck.FailAnswer
	}
	if !*got.Flagged {
		return guardcheck.Verdict{Action: guardcheck.Allow}, nil
	}
	if l.hide {
		if masked, ok := hidden(text, got); ok {
			return guardcheck.Verdict{Action: guardcheck.Replace, Texts: []string{masked}}, nil
		}
	}
	return guardcheck.Verdict{Action: guardcheck.Block}, nil
}

// hidden masks what the reply located. It reports false unless every detection
// is of a kind the payload locates and every span can be trusted.
func hidden(text string, got reply) (string, bool) {
	detections := 0
	for _, b := range got.Breakdown {
		if !b.Detected {
			continue
		}
		detections++
		if !slices.ContainsFunc(got.Payload, func(m match) bool { return m.Detector == b.Detector }) {
			return "", false
		}
	}
	if detections == 0 || len(got.Payload) == 0 {
		return "", false
	}
	spans := make([]guardcheck.Span, 0, len(got.Payload))
	for _, m := range got.Payload {
		start, end, ok := runeSpan(text, m)
		if !ok {
			return "", false
		}
		label := m.Detector
		if len(m.Labels) > 0 {
			label = m.Labels[0]
		}
		label = strings.Trim(notLabel.ReplaceAllString(strings.ToUpper(label), "_"), "_")
		spans = append(spans, guardcheck.Span{Start: start, End: end, With: "[" + label + "]"})
	}
	return guardcheck.Mask(text, spans)
}

// runeSpan reads a span in code points. Its unit is not documented, so it is
// used only when the text there is the text the reply names: tried as code
// points, then as bytes.
func runeSpan(text string, m match) (int, int, bool) {
	if m.Start == nil || m.End == nil || m.Text == "" || *m.Start < 0 || *m.End <= *m.Start {
		return 0, 0, false
	}
	s, e := *m.Start, *m.End
	if runes := []rune(text); e <= len(runes) && string(runes[s:e]) == m.Text {
		return s, e, true
	}
	if e <= len(text) && text[s:e] == m.Text && utf8.RuneStart(text[s]) {
		start := utf8.RuneCountInString(text[:s])
		return start, start + utf8.RuneCountInString(m.Text), true
	}
	return 0, 0, false
}
