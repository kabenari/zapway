package dataplane

// Decisions (WI-59): POST /v1/decisions in OpenAI's format, translated by each
// provider adapter.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// OpenAI's limits on a decision request.
const (
	maxQuestions = 400
	minChoices   = 2
	maxChoices   = 255
	minLevels    = 2
	maxLevels    = 10
	// imageTokens is what an input image is estimated at.
	imageTokens = 1600
)

// decodeDecision validates the request body. Unknown fields are refused, never
// dropped. Error messages never echo body content.
func decodeDecision(raw []byte) (*canonical.DecisionRequest, *apiError) {
	invalid := func(msg string) (*canonical.DecisionRequest, *apiError) {
		e := errInvalidRequest(msg)
		return nil, &e
	}
	var req canonical.DecisionRequest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		return invalid("The request body is not a valid decision request: check the field names and types.")
	}
	in := bytes.TrimSpace(req.Input)
	switch {
	case req.Model == "":
		return invalid("'model' is required.")
	case len(in) == 0 || (in[0] != '"' && in[0] != '[') || string(in) == `""` || string(in) == "[]":
		return invalid("'input' must be a non-empty string or array.")
	case len(req.Questions) == 0 || len(req.Questions) > maxQuestions:
		return invalid("'questions' must hold 1 to 400 questions.")
	}
	names := map[string]bool{}
	for i, q := range req.Questions {
		where := "questions[" + strconv.Itoa(i) + "]: "
		if t := bytes.TrimSpace(q.Instructions); len(t) == 0 || (t[0] != '"' && t[0] != '[') {
			return invalid(where + "'instructions' is required.")
		}
		if q.Name != "" && names[q.Name] {
			return invalid(where + "'name' must be unique.")
		}
		names[q.Name] = true
		if (q.Choices != nil && q.Type != canonical.DecisionChoice) || (q.Levels != nil && q.Type != canonical.DecisionScore) {
			return invalid(where + "a field does not belong to this question type.")
		}
		switch q.Type {
		case canonical.DecisionPredicate:
		case canonical.DecisionChoice:
			if len(q.Choices) < minChoices || len(q.Choices) > maxChoices {
				return invalid(where + "'choices' must hold 2 to 255 entries.")
			}
			values := map[string]bool{}
			for _, ch := range q.Choices {
				v := strings.TrimSpace(string(ch.Value))
				if v == "" || (v[0] != '"' && v != "true" && v != "false") || values[v] {
					return invalid(where + "each choice needs a unique string or boolean 'value'.")
				}
				values[v] = true
			}
		case canonical.DecisionScore:
			if len(q.Levels) < minLevels || len(q.Levels) > maxLevels {
				return invalid(where + "'levels' must hold 2 to 10 entries.")
			}
			for _, l := range q.Levels {
				if l.Label == "" {
					return invalid(where + "each level needs a 'label'.")
				}
			}
		default:
			return invalid(where + "'type' must be predicate, choice or score.")
		}
	}
	return &req, nil
}

// decisionTokens estimates the input of req for admission. An inline image is
// counted as one image, not as its bytes.
func decisionTokens(raw []byte) int {
	n, images := len(raw), 0
	for rest := raw; ; {
		i := bytes.Index(rest, []byte(`"data:`))
		if i < 0 {
			break
		}
		end := bytes.IndexByte(rest[i+1:], '"')
		if end < 0 {
			break
		}
		n -= end
		images++
		rest = rest[i+1+end:]
	}
	return estimateTokens(max(n, 0)) + images*imageTokens
}

// serveDecision handles POST /v1/decisions with the same lifecycle as chat.
func (h *chatHandler) serveDecision(w http.ResponseWriter, r *http.Request) {
	c := h.newCall(w, r, canonical.SurfaceDecisions)
	defer c.finish()
	c.runDecision()
}

func (c *call) runDecision() {
	h := c.h

	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}
	raw, apiErr := readBody(c.r.Body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	if raw, ok = c.guardInput(eff, raw); !ok {
		return
	}
	req, apiErr := decodeDecision(raw)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	tags, ok := c.metadataAndModel(eff, req.Model)
	if !ok {
		return
	}
	plan, in, ok := c.routeFor(snap, key, eff, tags, req.Model, provider.CapDecisions, false)
	if !ok {
		return
	}
	estimated := decisionTokens(raw)
	rates, providers, _ := h.planPricing(plan)
	plan, ok = c.admit(snap, key, req.Model, plan, in, policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff, Rates: rates, Providers: providers,
		NoOutput: true, InputTokens: estimated, BudgetOnly: c.budgetOnly(),
	})
	if !ok {
		return
	}

	var resp *canonical.DecisionResponse
	res, ok := c.runPlan(key, req.Model, plan, c.limited(snap, nil, func(ctx context.Context, l *router.Leaf) error {
		c.bindLeaf(l)
		up := *req // shared across attempts: copy, then rewrite the model
		up.Model = l.Model.UpstreamID
		var err error
		resp, err = h.targets.get(snap, l.Provider).decider.Decide(ctx, &up)
		c.attemptErr = err
		c.maybeBilled = c.maybeBilled || !refusedUnbilled(err)
		return err
	}))
	if !ok {
		return
	}
	res.Cancel()

	u, src := canonical.Usage{PromptTokens: estimated, TotalTokens: estimated}, telemetry.UsageEstimated
	if resp.Usage != nil && resp.Usage.PromptTokens+resp.Usage.CompletionTokens > 0 {
		u, src = *resp.Usage, telemetry.UsageProvider
	}
	c.setUsage(u, src)
	c.decisionReply(res.Leaf, req, resp, u)
}

// decisionReply renders the answers in OpenAI's shape.
func (c *call) decisionReply(l *router.Leaf, req *canonical.DecisionRequest, resp *canonical.DecisionResponse, u canonical.Usage) {
	unreadable := apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an unreadable response."}
	if len(resp.Answers) != len(req.Questions) {
		c.reject(unreadable)
		return
	}
	// The answers hold only the caller's own values, but an output rule may
	// still refuse one of them; a changed value would no longer be the choice.
	var said []string
	for _, a := range resp.Answers {
		if a.Choice != nil {
			said = append(said, string(a.Choice))
		}
		for _, p := range a.Probabilities {
			said = append(said, p.Label, string(p.Value))
		}
		if a.Name != nil {
			said = append(said, *a.Name)
		}
	}
	text := strings.Join(said, "\n")
	checked, ok := c.guardText(text)
	if !ok {
		return
	}
	if checked != text {
		c.reject(errContentBlocked)
		return
	}
	body, err := json.Marshal(map[string]any{
		"answers": resp.Answers,
		"model":   req.Model,
		"usage": map[string]any{
			"input_tokens":          u.PromptTokens,
			"input_tokens_details":  map[string]int{"cached_tokens": u.CachedTokens, "cache_write_tokens": u.CacheCreationTokens},
			"output_tokens":         u.CompletionTokens,
			"output_tokens_details": map[string]int{"reasoning_tokens": u.ReasoningTokens},
			"total_tokens":          u.PromptTokens + u.CompletionTokens,
		},
	})
	if err != nil {
		c.reject(unreadable)
		return
	}
	c.sendReply(l, "application/json", body)
}
