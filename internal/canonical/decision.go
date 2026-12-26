package canonical

import "encoding/json"

// SurfaceDecisions is POST /v1/decisions.
const SurfaceDecisions Surface = "decisions"

// Decision question and answer types.
const (
	DecisionPredicate = "predicate"
	DecisionChoice    = "choice"
	DecisionScore     = "score"
	DecisionRefusal   = "refusal"
)

// DecisionRequest is a decision request in OpenAI's shape.
type DecisionRequest struct {
	Model string `json:"model"`
	// Input is a string, or an array of messages and tool items.
	Input              json.RawMessage    `json:"input"`
	Questions          []DecisionQuestion `json:"questions"`
	PromptCacheKey     *string            `json:"prompt_cache_key,omitempty"`
	PromptCacheOptions json.RawMessage    `json:"prompt_cache_options,omitempty"`
	SafetyIdentifier   *string            `json:"safety_identifier,omitempty"`
}

// DecisionQuestion is one question about the input.
type DecisionQuestion struct {
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
	// Instructions is a string or an array of content parts.
	Instructions json.RawMessage  `json:"instructions"`
	Choices      []DecisionOption `json:"choices,omitempty"` // type choice
	Levels       []DecisionLevel  `json:"levels,omitempty"`  // type score, lowest first
}

// DecisionOption is one choice of a choice question.
type DecisionOption struct {
	Value       json.RawMessage `json:"value"` // a string or a bool
	Description string          `json:"description,omitempty"`
}

// DecisionLevel is one level of a score question.
type DecisionLevel struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// DecisionResponse is the typed answers, in question order.
type DecisionResponse struct {
	Answers []DecisionAnswer `json:"answers"`
	Model   string           `json:"model"`
	Usage   *Usage           `json:"usage,omitempty"`
}

// DecisionAnswer answers one question. The fields set depend on Type.
type DecisionAnswer struct {
	Type          string                `json:"type"`
	Name          *string               `json:"name"`
	Probability   *float64              `json:"probability,omitempty"` // predicate
	Choice        json.RawMessage       `json:"choice,omitempty"`      // choice
	Score         *float64              `json:"score,omitempty"`       // score
	Confidence    *float64              `json:"confidence,omitempty"`
	Probabilities []DecisionProbability `json:"probabilities,omitempty"`
}

// DecisionProbability is the probability of one choice or level.
type DecisionProbability struct {
	Label       string          `json:"label,omitempty"` // score
	Value       json.RawMessage `json:"value"`
	Probability float64         `json:"probability"`
}
