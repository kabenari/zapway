package benchmark

import (
	"testing"

	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/store"
)

func TestScoring(t *testing.T) {
	row := datasets.Row{Prompt: "p", Expected: "Yes"}
	for answer, want := range map[string]int{" Yes \n": 1000, "yes": 0, "no": 0} {
		if got := (Settings{Scorer: ScorerExact}).score(row, answer); got != want {
			t.Errorf("exact %q = %d, want %d", answer, got, want)
		}
	}
	if got := (Settings{Scorer: ScorerExact, IgnoreCase: true}).score(row, "yes"); got != 1000 {
		t.Errorf("ignore case = %d", got)
	}
	if got := (Settings{Scorer: ScorerExact}).score(datasets.Row{Prompt: "p"}, "x"); got != -1 {
		t.Errorf("no expected answer = %d, want unscored", got)
	}
	rules := Settings{Scorer: ScorerRules, Rules: []Rule{{Type: "not_contains", Value: "sorry"}, {Type: "max_chars", Value: "3"}}}
	if got := rules.score(row, "four"); got != 500 {
		t.Errorf("rules = %d", got)
	}
	for reply, want := range map[string]int{"5": 1000, "Score: 3": 500, "1.": 0, "ten": -1, "42": -1, "": -1} {
		if got := judgeScore(reply); got != want {
			t.Errorf("judge %q = %d, want %d", reply, got, want)
		}
	}
}

// TestNoClearWinner: a lead inside the noise, or on too few rows, names nobody.
func TestNoClearWinner(t *testing.T) {
	report := func(a, b []int) Report {
		var results []store.BenchmarkResult
		for i := range a {
			for m, v := range []int{a[i], b[i]} {
				results = append(results, store.BenchmarkResult{Row: i, Model: m, Status: store.ResultDone, ScoreMilli: v})
			}
		}
		return BuildReport(Settings{Models: []string{"p/a", "p/b"}}, make([]datasets.Row, len(a)), results)
	}
	for name, r := range map[string]Report{
		"noisy":    report([]int{1000, 1000, 0, 1000, 0, 1000}, []int{0, 1000, 1000, 0, 1000, 0}),
		"too few":  report([]int{1000, 1000, 1000}, []int{0, 0, 0}),
		"close":    report([]int{520, 520, 520, 520, 520}, []int{500, 500, 500, 500, 500}),
		"unscored": report([]int{-1, -1, -1, -1, -1}, []int{-1, -1, -1, -1, -1}),
	} {
		if r.Winner != "" || r.Verdict != NoClearWinner {
			t.Errorf("%s: %q", name, r.Verdict)
		}
	}
	if r := report([]int{0, 0, 0, 0, 0}, []int{1000, 1000, 1000, 1000, 750}); r.Winner != "p/b" {
		t.Errorf("clear lead: %q", r.Verdict)
	}
}
