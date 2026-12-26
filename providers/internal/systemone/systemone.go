// Package systemone translates OpenAI-format decision requests to the question
// map that Gemini and TypeSafe share (noul, choice, score), and their answers
// back. Anything that cannot be expressed is refused, never dropped.
package systemone

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/providers/internal/rest"
)

const noul = "noul"

// Question is one entry of the question map.
type Question struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

// Answer is one entry of the answer map.
type Answer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Choice        *string            `json:"choice"`
	Score         *float64           `json:"score"`
	Confidence    *float64           `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// key is the name question i goes by upstream: caller names may not be valid
// keys there, or may be absent.
func key(i int) string { return "q" + strconv.Itoa(i) }

// Strict decodes raw into v, refusing fields v does not have.
func Strict(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Check refuses the request fields only OpenAI has.
func Check(req *canonical.DecisionRequest) error {
	if req.PromptCacheKey != nil || req.PromptCacheOptions != nil || req.SafetyIdentifier != nil {
		return rest.Unsupported("This provider does not support 'prompt_cache_key', 'prompt_cache_options' or 'safety_identifier'.")
	}
	return nil
}

// Questions translates req.Questions.
func Questions(req *canonical.DecisionRequest) (map[string]Question, error) {
	out := make(map[string]Question, len(req.Questions))
	for i, q := range req.Questions {
		text, err := Text(q.Instructions)
		if err != nil {
			return nil, err
		}
		w := Question{Instructions: text}
		switch q.Type {
		case canonical.DecisionPredicate:
			w.Type = noul
		case canonical.DecisionChoice:
			criteria := make(map[string]string, len(q.Choices))
			for _, c := range q.Choices {
				k, ok := optionKey(c.Value)
				if !ok {
					return nil, rest.Unsupported("A choice value must be a non-empty string of at most 128 characters without surrounding spaces, or a boolean.")
				}
				if _, dup := criteria[k]; dup {
					return nil, rest.Unsupported("This provider cannot tell a boolean choice from the string with the same spelling.")
				}
				criteria[k] = c.Description
			}
			w.Type, w.Criteria = canonical.DecisionChoice, criteria
		case canonical.DecisionScore:
			levels := make([]string, len(q.Levels))
			for j, l := range q.Levels {
				levels[j] = l.Label
				if l.Description != "" {
					levels[j] += ": " + l.Description
				}
			}
			w.Type, w.Criteria = canonical.DecisionScore, levels
		default:
			return nil, rest.Unsupported("This provider does not support that question type.")
		}
		out[key(i)] = w
	}
	return out, nil
}

func optionKey(v json.RawMessage) (string, bool) {
	var b bool
	if json.Unmarshal(v, &b) == nil {
		return strconv.FormatBool(b), true
	}
	var s string
	if json.Unmarshal(v, &s) != nil || s == "" || len(s) > 128 || strings.TrimSpace(s) != s ||
		strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", false
	}
	return s, true
}

// Text reads a string, or an array of input_text parts.
func Text(raw json.RawMessage) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := Strict(raw, &parts); err != nil || len(parts) == 0 {
		return "", rest.Unsupported("This provider accepts text instructions only.")
	}
	texts := make([]string, len(parts))
	for i, p := range parts {
		if p.Type != "input_text" {
			return "", rest.Unsupported("This provider accepts text instructions only.")
		}
		texts[i] = p.Text
	}
	return strings.Join(texts, "\n"), nil
}

// Part is one input_text or input_image part.
type Part struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
}

// Input reads req.Input as parts. A string is one text part; an array must hold
// user messages only, because neither provider has roles or tool items.
func Input(raw json.RawMessage) ([]Part, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []Part{{Type: "input_text", Text: s}}, nil
	}
	refused := rest.Unsupported("This provider takes text or user messages as input: no other roles, tool calls or extra fields.")
	var msgs []struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := Strict(raw, &msgs); err != nil || len(msgs) == 0 {
		return nil, refused
	}
	var out []Part
	for _, m := range msgs {
		if (m.Type != "" && m.Type != "message") || m.Role != "user" {
			return nil, refused
		}
		if json.Unmarshal(m.Content, &s) == nil {
			out = append(out, Part{Type: "input_text", Text: s})
			continue
		}
		var parts []Part
		if err := Strict(m.Content, &parts); err != nil || len(parts) == 0 {
			return nil, refused
		}
		for _, p := range parts {
			if p.Type != "input_text" && p.Type != "input_image" {
				return nil, refused
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// Answers maps the upstream answers back, in question order. A missing or
// mistyped answer is an error.
func Answers(req *canonical.DecisionRequest, got map[string]Answer) ([]canonical.DecisionAnswer, error) {
	out := make([]canonical.DecisionAnswer, len(req.Questions))
	for i, q := range req.Questions {
		a, ok := got[key(i)]
		if !ok {
			return nil, rest.Unreadable()
		}
		res := canonical.DecisionAnswer{Type: q.Type, Name: Name(q), Confidence: a.Confidence}
		switch q.Type {
		case canonical.DecisionPredicate:
			if a.Noul == nil {
				return nil, rest.Unreadable()
			}
			// OpenAI's predicate answer is the probability alone.
			res.Probability, res.Confidence = a.Noul, nil
		case canonical.DecisionChoice:
			if a.Choice == nil {
				return nil, rest.Unreadable()
			}
			for _, c := range q.Choices {
				k, _ := optionKey(c.Value)
				res.Probabilities = append(res.Probabilities, canonical.DecisionProbability{Value: c.Value, Probability: a.Probabilities[k]})
				if k == *a.Choice {
					res.Choice = c.Value
				}
			}
			if res.Choice == nil {
				return nil, rest.Unreadable()
			}
		case canonical.DecisionScore:
			if a.Score == nil {
				return nil, rest.Unreadable()
			}
			res.Score = a.Score
			for j, l := range q.Levels {
				res.Probabilities = append(res.Probabilities, canonical.DecisionProbability{
					Label: l.Label, Value: json.RawMessage(strconv.Itoa(j)), Probability: a.Probabilities[strconv.Itoa(j)]})
			}
		}
		out[i] = res
	}
	return out, nil
}

// Name is the answer name of q; null when the question has none.
func Name(q canonical.DecisionQuestion) *string {
	if q.Name == "" {
		return nil
	}
	return &q.Name
}
