package reqtypes

import (
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

// MinSure is the difficulty confidence a request needs to be counted in the
// estimated saving.
const MinSure = 0.6

// Ways a Summary groups.
const (
	GroupKey            = "key"
	GroupTeam           = "team"
	GroupServiceAccount = "service_account"
	GroupModel          = "model"
)

// Group is the labelled requests of one key, team, service account or model.
type Group struct {
	Labelled          int
	Difficulty, Kinds map[string]int
}

// Summary adds labels up. It never scales a figure to requests that were not
// labelled.
type Summary struct {
	by      string
	compare map[string]pricing.Rates

	Labelled, Private, Failed     int
	Groups                        map[string]*Group // by id; "" is none
	Models                        map[string]int    // labelled requests by serving model
	difficultySure, kindSure      float64
	LabelCostNanoUSD, labelMillis int64
	called                        int
	// Counted requests are those the saving is worked out on.
	Counted   int
	savedNano int64
}

// NewSummary groups by one of the Group constants. compare holds the price of
// the cheaper model of each difficulty that has one.
func NewSummary(by string, compare map[string]pricing.Rates) *Summary {
	return &Summary{by: by, compare: compare, Groups: map[string]*Group{}, Models: map[string]int{}}
}

// Add adds one label.
func (s *Summary) Add(l store.RequestLabel) {
	s.LabelCostNanoUSD += l.LabelCostNanoUSD
	if l.LabelModel != "" {
		s.called++
		s.labelMillis += l.LabelMillis
	}
	switch l.Status {
	case store.LabelPrivate:
		s.Private++
		return
	case store.LabelFailed:
		s.Failed++
		return
	}
	s.Labelled++
	s.difficultySure += l.DifficultyConfidence
	s.kindSure += l.KindConfidence
	model := l.Provider + "/" + l.Model
	s.Models[model]++
	id := map[string]string{GroupKey: l.KeyID, GroupTeam: l.TeamID, GroupServiceAccount: l.ServiceAccountID, GroupModel: model}[s.by]
	g := s.Groups[id]
	if g == nil {
		g = &Group{Difficulty: map[string]int{}, Kinds: map[string]int{}}
		s.Groups[id] = g
	}
	g.Labelled++
	g.Difficulty[l.Difficulty]++
	g.Kinds[l.Kind]++
	if rates, ok := s.compare[l.Difficulty]; ok && l.DifficultyConfidence >= MinSure {
		s.Counted++
		// The same tokens at the cheaper price, and never below zero.
		other := rates.Cost(canonical.Usage{PromptTokens: int(l.InputTokens), CompletionTokens: int(l.OutputTokens),
			TotalTokens: int(l.InputTokens + l.OutputTokens)})
		s.savedNano += max(l.CostNanoUSD-other, 0)
	}
}

// Confidence is the mean confidence of the labelled requests.
func (s *Summary) Confidence() (difficulty, kind float64) {
	if s.Labelled == 0 {
		return 0, 0
	}
	return s.difficultySure / float64(s.Labelled), s.kindSure / float64(s.Labelled)
}

// LabelMillis is the mean delay of the requests a decision model was asked
// about.
func (s *Summary) LabelMillis() int64 {
	if s.called == 0 {
		return 0
	}
	return s.labelMillis / int64(s.called)
}

// Saved is the estimated saving after the cost of labelling. ok is false with
// no cheaper models or no labelled requests: then there is no figure.
func (s *Summary) Saved() (nano int64, ok bool) {
	if len(s.compare) == 0 || s.Counted == 0 {
		return 0, false
	}
	return s.savedNano - s.LabelCostNanoUSD, true
}
