package benchmark

// Smart routing in a benchmark (WI-88): the run's models are the first model of
// each target of a smart config, every row is labelled once more, and the
// report sets what the config's rules would have picked beside the default and
// beside picking at random for the same cost. No saving is claimed.

import (
	"encoding/json"
	"math"
	"slices"

	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/store"
)

// SmartTarget is one target of the config as the run took it.
type SmartTarget struct {
	Name  string `json:"name"`
	Model string `json:"model"` // its first model, one of the run's
	// MaxInputTokens is what the config or the catalogue says it takes; 0 is
	// not known, which is a no.
	MaxInputTokens int `json:"max_input_tokens"`
}

// Smart is a smart config as it was when the run started.
type Smart struct {
	Targets       []SmartTarget             `json:"targets"` // weakest first
	Default       int                       `json:"default"`
	Table         map[string]map[string]int `json:"table"`
	TimeLimitMS   int                       `json:"time_limit_ms"`
	MinConfidence float64                   `json:"min_confidence"`
	Model         string                    `json:"decision_model"`
	Backup        string                    `json:"backup,omitempty"`
	Answers       ask.Answers               `json:"answers"`
}

// labelOutput is the output tokens a label call's reservation allows for.
const labelOutput = 256

// columns is how many calls a row takes beside the judge's: one per model, and
// the label of a smart run, kept as the column after the models.
func (s Settings) columns() int {
	if s.Smart != nil {
		return len(s.Models) + 1
	}
	return len(s.Models)
}

// Columns is how many results a run stores for each row.
func (s Settings) Columns() int { return s.columns() }

// label is what a row's label call gave: the text of its result.
type label struct {
	Private              bool    `json:"private,omitempty"`
	Difficulty           string  `json:"difficulty,omitempty"`
	DifficultyConfidence float64 `json:"difficulty_confidence,omitempty"`
	Kind                 string  `json:"kind,omitempty"`
	KindConfidence       float64 `json:"kind_confidence,omitempty"`
}

// labelText is what of a row is sent to the decision model; false when the
// local rules keep it in, as they would a live request.
func (s Settings) labelText(row datasets.Row) (string, bool) {
	body, err := s.requestBody(s.Models[0], row)
	if err != nil {
		return "", false
	}
	return ask.Text("chat_completions", body)
}

// labelBound is the input tokens a label call of a row is bounded at: a token
// per byte of the request.
func (s Settings) labelBound(row datasets.Row) int {
	body, err := ask.Body(s.Smart.Model, row.Prompt, s.Smart.Answers)
	if err != nil {
		return len(row.Prompt) + inputOverhead
	}
	return len(body)
}

// pick is the target the config's rules choose for a row, given its label and
// how long that took.
func (sm *Smart) pick(row datasets.Row, l label, answered bool, millis int) int {
	tokens := (len(row.Prompt) + 3) / 4
	want := sm.Default
	if answered && !l.Private && millis <= sm.TimeLimitMS &&
		min(l.DifficultyConfidence, l.KindConfidence) >= sm.MinConfidence {
		if i, ok := sm.Table[l.Kind][l.Difficulty]; ok {
			want = i
		}
	}
	// The default takes what its config does not say it cannot: 0 is no limit
	// there, and an unknown capacity anywhere else.
	takes := func(i int) bool {
		limit := sm.Targets[i].MaxInputTokens
		return tokens <= limit || i == sm.Default && limit == 0
	}
	first := func(from int) int {
		for i := from; i >= 0 && i < len(sm.Targets); i++ {
			if takes(i) {
				return i
			}
		}
		return -1
	}
	if i := first(want); i >= 0 {
		return i
	}
	if !takes(sm.Default) {
		if i := first(sm.Default + 1); i >= 0 {
			return i
		}
	}
	return sm.Default
}

// Lines of a smart report.
const (
	LineSmart   = "smart"
	LineDefault = "default"
	LineRandom  = "random_at_same_cost"
)

// SmartLine is one way of choosing a model, over the compared rows. Quality is
// nil when the line cannot be had.
type SmartLine struct {
	Name         string   `json:"name"`
	Quality      *float64 `json:"quality"`
	CostUSD      float64  `json:"cost_usd"`
	LatencyAvgMS int      `json:"latency_avg_ms"`
}

// SmartReport is how a smart config did on the rows every model finished.
type SmartReport struct {
	ComparedRows int         `json:"compared_rows"`
	Lines        []SmartLine `json:"lines"`
	// RandomReachable is false when no random mix of these models costs what
	// smart routing did.
	RandomReachable bool   `json:"random_reachable"`
	Verdict         string `json:"verdict"`
}

// SmartBetter is the verdict when smart routing clearly scored higher than both
// the default and random picks of the same cost.
const SmartBetter = "smart routing scored higher"

// clearLead reports whether a's mean score is ahead of b's by more than the
// least lead and than the noise, over the same rows.
func clearLead(a, b []float64) bool {
	n := float64(len(a))
	if len(a) < minRows {
		return false
	}
	var lead float64
	for i := range a {
		lead += a[i] - b[i]
	}
	lead /= n
	var ss float64
	for i := range a {
		d := a[i] - b[i] - lead
		ss += d * d
	}
	return lead > max(minLead, 1.96*math.Sqrt(ss/(n-1)/n))
}

// smartReport builds the three lines. scores[m][i] is model m's score on the
// compared row rows[i] of the dataset.
func smartReport(s Settings, data []datasets.Row, results []store.BenchmarkResult, rows []int, scores [][]float64) *SmartReport {
	sm := s.Smart
	out := &SmartReport{Verdict: NoClearWinner, Lines: []SmartLine{{Name: LineSmart}, {Name: LineDefault}, {Name: LineRandom}}}
	type cell struct{ row, column int }
	at := map[cell]store.BenchmarkResult{}
	for _, r := range results {
		at[cell{r.Row, r.Model}] = r
	}
	model := make([]int, len(sm.Targets))
	for i, t := range sm.Targets {
		model[i] = max(slices.Index(s.Models, t.Model), 0)
	}
	defaultModel := model[sm.Default]

	var kept, chosen []int // compared rows that were labelled, and the model picked
	var smartScore, defaultScore []float64
	var smartCost, defaultCost int64
	var smartMS, defaultMS int
	totalCost := make([]int64, len(s.Models))
	totalMS := make([]int, len(s.Models))
	for i, row := range rows {
		got := at[cell{row, len(s.Models)}]
		// A row whose label was never made says nothing of smart routing.
		if got.Status != store.ResultDone && got.Status != store.ResultError {
			continue
		}
		var l label
		answered := got.Status == store.ResultDone && json.Unmarshal([]byte(got.Answer), &l) == nil
		m := model[sm.pick(data[row], l, answered, got.LatencyMilli)]
		kept, chosen = append(kept, i), append(chosen, m)
		picked, def := at[cell{row, m}], at[cell{row, defaultModel}]
		smartScore, defaultScore = append(smartScore, scores[m][i]), append(defaultScore, scores[defaultModel][i])
		smartCost += picked.CostNano + got.CostNano
		smartMS += picked.LatencyMilli + min(got.LatencyMilli, sm.TimeLimitMS)
		defaultCost += def.CostNano
		defaultMS += def.LatencyMilli
		for k := range s.Models {
			c := at[cell{row, k}]
			totalCost[k] += c.CostNano
			totalMS[k] += c.LatencyMilli
		}
	}
	n := len(kept)
	out.ComparedRows = n
	if n == 0 {
		return out
	}
	mean := func(v []float64) *float64 {
		var sum float64
		for _, x := range v {
			sum += x
		}
		sum /= float64(len(v))
		return &sum
	}
	out.Lines[0].Quality, out.Lines[0].CostUSD, out.Lines[0].LatencyAvgMS = mean(smartScore), usd(smartCost), smartMS/n
	out.Lines[1].Quality, out.Lines[1].CostUSD, out.Lines[1].LatencyAvgMS = mean(defaultScore), usd(defaultCost), defaultMS/n

	// Random picks in smart routing's own mix, moved towards the dearest model
	// until they cost what smart routing did, its label calls included.
	mix := make([]float64, len(s.Models))
	for _, m := range chosen {
		mix[m] += 1 / float64(n)
	}
	expected := func(v func(m int) float64) float64 {
		var sum float64
		for m, p := range mix {
			sum += p * v(m)
		}
		return sum
	}
	dearest := 0
	for m, c := range totalCost {
		if c > totalCost[dearest] {
			dearest = m
		}
	}
	base := expected(func(m int) float64 { return float64(totalCost[m]) })
	gap := float64(smartCost) - base
	move := 0.0
	// Costs are whole nano-USD: less than one is rounding.
	if math.Abs(gap) >= 1 {
		move = gap / (float64(totalCost[dearest]) - base)
		if !(move >= 0 && move <= 1) {
			return out
		}
	}
	for m := range mix {
		mix[m] *= 1 - move
	}
	mix[dearest] += move
	randomScore := make([]float64, n)
	for j, i := range kept {
		randomScore[j] = expected(func(m int) float64 { return scores[m][i] })
	}
	out.RandomReachable = true
	out.Lines[2].Quality = mean(randomScore)
	out.Lines[2].CostUSD = expected(func(m int) float64 { return float64(totalCost[m]) }) / 1e9
	out.Lines[2].LatencyAvgMS = int(math.Round(expected(func(m int) float64 { return float64(totalMS[m]) }) / float64(n)))
	if clearLead(smartScore, defaultScore) && clearLead(smartScore, randomScore) {
		out.Verdict = SmartBetter
	}
	return out
}
