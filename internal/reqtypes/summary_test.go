package reqtypes

import (
	"testing"

	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
)

func TestEstimate(t *testing.T) {
	rates, err := pricing.ParseModelOverride([]byte(`{"input_per_mtok":1,"output_per_mtok":1}`))
	if err != nil {
		t.Fatal(err)
	}
	row := func(difficulty string, sure float64, cost int64) store.RequestLabel {
		return store.RequestLabel{Status: store.LabelLabelled, KeyID: "k", Difficulty: difficulty, DifficultyConfidence: sure,
			Kind: "chat", InputTokens: 1000, OutputTokens: 1000, CostNanoUSD: cost, LabelCostNanoUSD: 10, LabelModel: "d/m", LabelMillis: 4}
	}
	// 2,000 tokens at $1 per million are 2,000,000 nano-USD.
	add := func(s *Summary) {
		s.Add(row("simple", 0.9, 5_000_000)) // saves 3,000,000
		s.Add(row("simple", 0.6, 1_000_000)) // cheaper already: counts as 0
		s.Add(row("simple", 0.5, 9_000_000)) // not sure enough
		s.Add(row("hard", 0.9, 9_000_000))   // no cheaper model
		s.Add(store.RequestLabel{Status: store.LabelFailed, LabelCostNanoUSD: 7})
		s.Add(store.RequestLabel{Status: store.LabelPrivate})
	}
	s := NewSummary(GroupKey, map[string]pricing.Rates{"simple": rates})
	add(s)
	if got, ok := s.Saved(); !ok || got != 3_000_000-47 || s.Counted != 2 {
		t.Errorf("saved = %d %v, counted %d", got, ok, s.Counted)
	}
	if s.Labelled != 4 || s.Failed != 1 || s.Private != 1 || s.Groups["k"].Difficulty["simple"] != 3 || s.Models["/"] != 4 || s.LabelMillis() != 4 {
		t.Errorf("summary = %+v %+v", s, s.Groups["k"])
	}
	none := NewSummary(GroupKey, nil)
	add(none)
	if _, ok := none.Saved(); ok {
		t.Error("a figure with no cheaper model")
	}
	if _, ok := NewSummary(GroupKey, map[string]pricing.Rates{"simple": rates}).Saved(); ok {
		t.Error("a figure with no labels")
	}
	unsure := NewSummary(GroupKey, map[string]pricing.Rates{"simple": rates})
	unsure.Add(row("simple", 0.5, 9_000_000))
	unsure.Add(row("hard", 0.9, 9_000_000))
	if got, ok := unsure.Saved(); ok {
		t.Errorf("saved = %d with no counted request", got)
	}
}
