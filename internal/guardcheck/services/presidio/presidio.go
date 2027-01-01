// Package presidio checks text with a self-hosted Microsoft Presidio analyzer
// (WI-80). The anonymizer service is not used: the masks are made here.
package presidio

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"unicode/utf8"

	"github.com/zapway/zapway/internal/guardcheck"
)

const (
	actionHide  = "hide"
	actionBlock = "block"
)

var (
	entityPattern   = regexp.MustCompile(`^[A-Z0-9_]+$`)
	languagePattern = regexp.MustCompile(`^[a-z]{2,3}$`)
)

func init() {
	guardcheck.Register(guardcheck.Kind{
		ID: "presidio", Name: "Microsoft Presidio", Outside: true, CanHide: true,
		Docs:   "https://github.com/microsoft/presidio/tree/main/docs/api-docs",
		Does:   "Sends the text to the Presidio analyzer you run, which finds personal data. It is then hidden, or the text blocked.",
		Misses: "personal data the analyzer does not recognise. An analyzer on a private network must be listed in GW_ALLOWED_PRIVATE_HOSTS.",
		Fields: []guardcheck.Field{
			{Name: "analyzer_url", Label: "Analyzer address", Type: guardcheck.FieldURL, Required: true, Destination: true,
				Help: "The base address; /analyze is added. https, unless the host is listed in GW_ALLOWED_PRIVATE_HOSTS."},
			{Name: "language", Label: "Language", Type: guardcheck.FieldText, Default: "en", Help: "A two-letter code the analyzer has loaded."},
			{Name: "score", Label: "Lowest score", Type: guardcheck.FieldNumber, Default: "0.5", Help: "Findings below this, from 0 to 1, are ignored."},
			{Name: "entities", Label: "Entity types", Type: guardcheck.FieldText,
				Help: "Comma separated, such as EMAIL_ADDRESS, PHONE_NUMBER. Empty looks for all."},
			{Name: "action", Label: "When found", Type: guardcheck.FieldSelect, Default: actionHide,
				Options: []guardcheck.Option{{Value: actionHide, Label: "Hide it"}, {Value: actionBlock, Label: "Block the text"}}},
			{Name: "auth_header", Label: "Credential header", Type: guardcheck.FieldText, Help: "The header the credential travels in. Authorization when left empty."},
			{Name: "api_key", Label: "Credential", Type: guardcheck.FieldSecret, Help: "Optional. Sent as the header's whole value."},
		},
		Receiver: func(s map[string]string) string { return guardcheck.HostOf(s["analyzer_url"]) },
		New:      newChecker,
	})
}

type checker struct {
	url, header, key, language string
	score                      float64
	entities                   []string
	block                      bool
	client                     *http.Client
}

func newChecker(c guardcheck.Config) (guardcheck.Checker, error) {
	u, err := guardcheck.ServiceURL(c.Env, "analyzer_url", c.Settings["analyzer_url"])
	if err != nil {
		return nil, err
	}
	p := &checker{url: u.JoinPath("analyze").String(), key: c.Secrets["api_key"], client: c.Env.HTTP,
		language: c.Settings["language"], score: 0.5, entities: guardcheck.List(c.Settings["entities"]),
		block: c.Settings["action"] == actionBlock}
	if p.header, err = guardcheck.CredentialHeader("auth_header", c.Settings["auth_header"]); err != nil {
		return nil, err
	}
	if p.language == "" {
		p.language = "en"
	}
	if !languagePattern.MatchString(p.language) {
		return nil, errors.New("language must be a two or three letter code")
	}
	if v := c.Settings["score"]; v != "" {
		if p.score, err = strconv.ParseFloat(v, 64); err != nil || !(p.score >= 0 && p.score <= 1) {
			return nil, errors.New("score must be a number from 0 to 1")
		}
	}
	for _, e := range p.entities {
		if !entityPattern.MatchString(e) {
			return nil, errors.New("entities must be names of capitals, digits and underscores")
		}
	}
	return p, nil
}

// finding is one result of the analyzer. Its offsets count code points.
type finding struct {
	Type  string `json:"entity_type"`
	Start *int   `json:"start"`
	End   *int   `json:"end"`
}

// Check implements guardcheck.Checker.
func (p *checker) Check(ctx context.Context, r guardcheck.Request) (guardcheck.Verdict, error) {
	var none guardcheck.Verdict
	body := map[string]any{"text": r.Texts, "language": p.language, "score_threshold": p.score}
	if len(p.entities) > 0 {
		body["entities"] = p.entities
	}
	req, _, err := guardcheck.NewJSONRequest(ctx, p.url, body)
	if err != nil {
		return none, err
	}
	if p.key != "" {
		req.Header.Set(p.header, p.key)
	}
	raw, err := guardcheck.Send(p.client, req)
	if err != nil {
		return none, err
	}
	var found [][]finding
	if json.Unmarshal(raw, &found) != nil || len(found) != len(r.Texts) {
		return none, guardcheck.FailAnswer
	}
	texts := make([]string, len(r.Texts))
	hit := false
	for i, list := range found {
		if list == nil {
			return none, guardcheck.FailAnswer
		}
		spans := make([]guardcheck.Span, len(list))
		for j, f := range list {
			if !entityPattern.MatchString(f.Type) || f.Start == nil || f.End == nil ||
				*f.Start < 0 || *f.End <= *f.Start || *f.End > utf8.RuneCountInString(r.Texts[i]) {
				return none, guardcheck.FailAnswer
			}
			spans[j] = guardcheck.Span{Start: *f.Start, End: *f.End, With: "<" + f.Type + ">"}
		}
		hit = hit || len(spans) > 0
		var ok bool
		if texts[i], ok = guardcheck.Mask(r.Texts[i], spans); !ok {
			return none, guardcheck.FailAnswer
		}
	}
	switch {
	case !hit:
		return guardcheck.Verdict{Action: guardcheck.Allow}, nil
	case p.block:
		return guardcheck.Verdict{Action: guardcheck.Block}, nil
	}
	return guardcheck.Verdict{Action: guardcheck.Replace, Texts: texts}, nil
}
