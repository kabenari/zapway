package benchmark

import (
	"slices"

	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/store"
)

// A lead counts only when it is larger than this and than the noise.
const (
	minLead = 0.05
	minRows = 5
)

// NoClearWinner is the verdict when no model leads by enough.
const NoClearWinner = "no clear winner"

// ModelReport is one model's side of the comparison. Quality is the mean score,
// 0 to 1, over the rows every model finished; nil when there are none.
type ModelReport struct {
	Model            string   `json:"model"`
	Current          bool     `json:"current"`
	Answered         int      `json:"answered"`
	Errors           int      `json:"errors"`
	Interrupted      int      `json:"interrupted"`
	Quality          *float64 `json:"quality"`
	CostUSD          float64  `json:"cost_usd"`
	LatencyAvgMS     int      `json:"latency_avg_ms"`
	LatencyP95MS     int      `json:"latency_p95_ms"`
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
}

// Cell is one model's answer to one row.
type Cell struct {
	Status    string   `json:"status"`
	Answer    string   `json:"answer"`
	Score     *float64 `json:"score"`
	ErrorCode string   `json:"error_code"`
	CostUSD   float64  `json:"cost_usd"`
	LatencyMS int      `json:"latency_ms"`
}

// RowReport is one dataset row with each model's cell, in the models' order.
type RowReport struct {
	Prompt   string `json:"prompt"`
	Expected string `json:"expected"`
	Cells    []Cell `json:"cells"`
}

// Report compares the models of a run. CostUSD values are the usage the gateway
// recorded for the calls; UnconfirmedUSD bounds the calls whose usage was lost.
type Report struct {
	Models         []ModelReport `json:"models"`
	ComparedRows   int           `json:"compared_rows"`
	Winner         string        `json:"winner"` // "" = no clear winner
	Verdict        string        `json:"verdict"`
	CostUSD        float64       `json:"cost_usd"`
	JudgeCostUSD   float64       `json:"judge_cost_usd"`
	UnconfirmedUSD float64       `json:"unconfirmed_usd"`
	Rows           []RowReport   `json:"rows"`
	// Smart is set for a run of a smart config.
	Smart *SmartReport `json:"smart,omitempty"`
}

func usd(nano int64) float64 { return float64(nano) / 1e9 }

// BuildReport computes the report. results carry opened (plaintext) answers.
func BuildReport(s Settings, rows []datasets.Row, results []store.BenchmarkResult) Report {
	out := Report{Models: make([]ModelReport, len(s.Models)), Rows: make([]RowReport, len(rows)), Verdict: NoClearWinner}
	for i, m := range s.Models {
		out.Models[i] = ModelReport{Model: m, Current: i == 0}
	}
	for i, r := range rows {
		cells := make([]Cell, len(s.Models))
		for m := range cells {
			cells[m].Status = store.ResultPending
		}
		out.Rows[i] = RowReport{Prompt: r.Prompt, Expected: r.Expected, Cells: cells}
	}
	latencies := make([][]int, len(s.Models))
	var cost, judge, unconfirmed int64
	modelCost := make([]int64, len(s.Models))
	for _, r := range results {
		if r.Row >= len(rows) || r.Model >= len(s.Models) {
			continue
		}
		c := &out.Rows[r.Row].Cells[r.Model]
		*c = Cell{Status: r.Status, Answer: r.Answer, ErrorCode: r.ErrorCode, CostUSD: usd(r.CostNano), LatencyMS: r.LatencyMilli}
		if r.ScoreMilli >= 0 {
			v := float64(r.ScoreMilli) / 1000
			c.Score = &v
		}
		m := &out.Models[r.Model]
		switch r.Status {
		case store.ResultDone:
			m.Answered++
			latencies[r.Model] = append(latencies[r.Model], r.LatencyMilli)
		case store.ResultError:
			m.Errors++
		case store.ResultInterrupted:
			m.Interrupted++
		}
		m.PromptTokens += r.PromptTokens
		m.CompletionTokens += r.CompletionTokens
		modelCost[r.Model] += r.CostNano
		cost += r.CostNano
		judge += r.JudgeCostNano
		unconfirmed += r.ReservedNano
	}
	for i := range out.Models {
		out.Models[i].CostUSD = usd(modelCost[i])
		if l := latencies[i]; len(l) > 0 {
			slices.Sort(l)
			sum := 0
			for _, v := range l {
				sum += v
			}
			out.Models[i].LatencyAvgMS = sum / len(l)
			out.Models[i].LatencyP95MS = l[(len(l)*95+99)/100-1]
		}
	}
	out.CostUSD, out.JudgeCostUSD, out.UnconfirmedUSD = usd(cost), usd(judge), usd(unconfirmed)
	rowsCompared, scores := compare(&out)
	if s.Smart != nil {
		out.Smart = smartReport(s, rows, results, rowsCompared, scores)
	}
	return out
}

// compare scores the models over the rows all of them finished, a failed call
// counting as 0, and names a winner only when its lead is clear.
// It returns the rows compared and each model's score on them.
func compare(out *Report) (compared []int, scores [][]float64) {
	scores = make([][]float64, len(out.Models))
rows:
	for at, r := range out.Rows {
		row := make([]float64, len(r.Cells))
		for m, c := range r.Cells {
			switch {
			case c.Status == store.ResultError:
			case c.Status == store.ResultDone && c.Score != nil:
				row[m] = *c.Score
			default:
				continue rows
			}
		}
		// A row every model failed says nothing about quality.
		if !slices.ContainsFunc(r.Cells, func(c Cell) bool { return c.Status == store.ResultDone }) {
			continue
		}
		compared = append(compared, at)
		for m, v := range row {
			scores[m] = append(scores[m], v)
		}
	}
	n := len(scores[0])
	out.ComparedRows = n
	if n == 0 {
		return compared, scores
	}
	best := 0
	means := make([]float64, len(scores))
	for m, s := range scores {
		for _, v := range s {
			means[m] += v
		}
		means[m] /= float64(n)
		v := means[m]
		out.Models[m].Quality = &v
		if means[m] > means[best] {
			best = m
		}
	}
	for m := range scores {
		if m != best && !clearLead(scores[best], scores[m]) {
			return compared, scores
		}
	}
	out.Winner = out.Models[best].Model
	out.Verdict = out.Winner + " scored higher"
	return compared, scores
}
