package benchmark

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/store"
)

type smartRow struct {
	difficulty         string
	labelMS            int
	cheapRight, dearOK bool
}

// smartRun builds a finished run of p/s and p/d: p/s costs 100 nano-USD and
// takes 10 ms a row, p/d 1000 and 50 ms, a label 10.
func smartRun(def int, rows []smartRow) Report {
	s := Settings{Models: []string{"p/s", "p/d"}, Smart: &Smart{Default: def, TimeLimitMS: 300, MinConfidence: 0.6,
		Targets: []SmartTarget{{Name: "small", Model: "p/s", MaxInputTokens: 1000}, {Name: "big", Model: "p/d", MaxInputTokens: 1000}},
		Table:   map[string]map[string]int{"chat": {"simple": 0, "hard": 1}}}}
	data := make([]datasets.Row, len(rows))
	var results []store.BenchmarkResult
	for i, r := range rows {
		data[i].Prompt = fmt.Sprintf("q%d", i)
		for m, right := range []bool{r.cheapRight, r.dearOK} {
			score := 0
			if right {
				score = 1000
			}
			results = append(results, store.BenchmarkResult{Row: i, Model: m, Status: store.ResultDone, ScoreMilli: score,
				CostNano: []int64{100, 1000}[m], LatencyMilli: []int{10, 50}[m]})
		}
		text, _ := json.Marshal(label{Difficulty: r.difficulty, DifficultyConfidence: 0.9, Kind: "chat", KindConfidence: 0.9})
		results = append(results, store.BenchmarkResult{Row: i, Model: 2, Status: store.ResultDone, ScoreMilli: -1,
			CostNano: 10, LatencyMilli: r.labelMS, Answer: string(text)})
	}
	return BuildReport(s, data, results)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

// The three lines, worked out by hand.
func TestSmartReportArithmetic(t *testing.T) {
	// Rows 0 to 2 go to small. Row 3 is simple too, but its label came after the
	// time limit: the default. Rows 4 and 5 are hard.
	r := smartRun(1, []smartRow{{"simple", 20, true, true}, {"simple", 20, true, true}, {"simple", 20, true, true},
		{"simple", 999, true, true}, {"hard", 20, false, true}, {"hard", 20, false, true}}).Smart
	if r.ComparedRows != 6 || !r.RandomReachable || r.Verdict != NoClearWinner {
		t.Fatalf("report = %+v", r)
	}
	smart, def, random := r.Lines[0], r.Lines[1], r.Lines[2]
	// 3 x 100 + 3 x 1000 + 6 labels; delays 3 x 30, 50+300, 2 x 70.
	if !near(*smart.Quality, 1) || !near(smart.CostUSD, 3360e-9) || smart.LatencyAvgMS != 96 {
		t.Errorf("smart = %v %v %v", *smart.Quality, smart.CostUSD, smart.LatencyAvgMS)
	}
	if !near(*def.Quality, 1) || !near(def.CostUSD, 6000e-9) || def.LatencyAvgMS != 50 {
		t.Errorf("default = %+v", def)
	}
	// Half and half costs 3300; 60 more moves 1/45 of small's half to big.
	small := 0.5 * 44 / 45
	if !near(*random.Quality, small*4/6+(1-small)) || math.Abs(random.CostUSD-3360e-9) > 1e-15 || random.LatencyAvgMS != 30 {
		t.Errorf("random = %v %v %v", *random.Quality, random.CostUSD, random.LatencyAvgMS)
	}
}

func TestSmartReportVerdict(t *testing.T) {
	var rows []smartRow
	for range 6 {
		rows = append(rows, smartRow{"simple", 20, true, true}, smartRow{"hard", 20, false, true})
	}
	if r := smartRun(0, rows).Smart; r.Verdict != SmartBetter || !near(*r.Lines[0].Quality, 1) || !near(*r.Lines[1].Quality, 0.5) {
		t.Errorf("verdict = %+v", r)
	}
	// Everything on the dearest model costs less than smart routing with its
	// labels, and no mix of random picks costs more than that.
	all := []smartRow{{"hard", 20, true, true}, {"hard", 20, true, true}}
	if r := smartRun(1, all).Smart; r.RandomReachable || r.Lines[2].Quality != nil || r.Verdict != NoClearWinner {
		t.Errorf("unreachable = %+v", r)
	}
}

// A default with a limit of its own gives way to a stronger target on a longer
// row.
func TestSmartPickOverTheDefaultsLimit(t *testing.T) {
	sm := &Smart{Targets: []SmartTarget{{MaxInputTokens: 1}, {MaxInputTokens: 1000}}}
	long := datasets.Row{Prompt: "more than four characters"}
	if got := sm.pick(long, label{}, false, 0); got != 1 {
		t.Errorf("over the default's limit: target %d", got)
	}
	sm.Targets[1].MaxInputTokens = 2
	if got := sm.pick(long, label{}, false, 0); got != 0 {
		t.Errorf("nothing takes it: target %d", got)
	}
	sm.Targets[0].MaxInputTokens = 0
	if got := sm.pick(long, label{}, false, 0); got != 0 {
		t.Errorf("no limit on the default: target %d", got)
	}
}
