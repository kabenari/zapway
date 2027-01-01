package admin

// The model comparison skill (WI-71): the benchmark (WI-77) a skill run starts.
// It is started as the person who asked for the run, with their rights as they
// are now, and through the checks of POST /benchmarks. It writes benchmark rows
// and nothing else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/store"
)

// Comparer implements skillrun.Comparer.
type Comparer struct {
	a    *api
	poll time.Duration
}

// NewComparer returns a Comparer over d.
func NewComparer(d Deps) *Comparer { return &Comparer{a: newAPI(d), poll: time.Second} }

// asRefusal gives the runner the message of an API error.
func asRefusal(err error) error {
	var ae apiError
	if errors.As(err, &ae) && ae.Status < 500 {
		return &skillrun.Refusal{Code: ae.Code, Message: ae.Message}
	}
	return err
}

// plan reads the run's input as a comparison and checks it for the user. Text
// after the JSON object, as a trigger appends, is ignored.
func (c *Comparer) plan(ctx context.Context, userID, keyID, input string, capNano int64) (context.Context, benchmarkInput, planned, error) {
	var in benchmarkInput
	var p planned
	u, err := c.a.st.GetUser(ctx, userID)
	if err != nil || u.Disabled {
		return ctx, in, p, &skillrun.Refusal{Code: "user_gone", Message: "whoever asked for the comparison is no longer a user"}
	}
	ctx = context.WithValue(ctx, ctxPrincipal, principal{User: u})
	dec := json.NewDecoder(strings.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return ctx, in, p, &skillrun.Refusal{Code: "invalid_comparison",
			Message: "a comparison's input is a JSON object with dataset_id, models, scorer and cost_cap_usd"}
	}
	in.KeyID = keyID
	// The run's own limit covers the benchmark, and leaves a quarter of it for
	// the explanation.
	if !(in.CostCapUSD > 0) || in.CostCapUSD*1e9 > float64(capNano)*3/4 {
		return ctx, in, p, &skillrun.Refusal{Code: "comparison_cap",
			Message: "cost_cap_usd must be more than 0 and at most three quarters of the run's cost limit"}
	}
	if c.a.cipher == nil {
		return ctx, in, p, asRefusal(masterKeyMissing())
	}
	p, err = c.a.plan(ctx, in)
	return ctx, in, p, asRefusal(err)
}

// Check refuses a comparison that could not be run.
func (c *Comparer) Check(ctx context.Context, userID, keyID, input string, capNano int64) error {
	_, _, _, err := c.plan(ctx, userID, keyID, input, capNano)
	return err
}

// Compare starts the benchmark and waits for it. When ctx ends the benchmark is
// cancelled, unless the gateway is stopping (keep). It returns the facts of the
// report and what the benchmark cost.
func (c *Comparer) Compare(ctx context.Context, userID, keyID, input string, capNano int64, keep func() bool) (string, int64, error) {
	ctx, in, p, err := c.plan(ctx, userID, keyID, input, capNano)
	if err != nil {
		return "", 0, err
	}
	b, err := c.a.startBenchmark(ctx, in, p)
	if err != nil {
		return "", 0, asRefusal(err)
	}
	t := time.NewTicker(c.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			if !keep() {
				c.cancel(context.WithoutCancel(ctx), b.ID)
			}
			return "", c.spent(context.WithoutCancel(ctx), b.ID), ctx.Err()
		case <-t.C:
		}
		now, err := c.a.st.GetBenchmark(ctx, b.ID)
		if errors.Is(err, store.ErrNotFound) {
			return "", 0, &skillrun.Refusal{Code: "benchmark_removed", Message: "the benchmark was removed"}
		}
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return "", 0, err
		}
		if now.Status != store.BenchmarkQueued && now.Status != store.BenchmarkRunning {
			break
		}
	}
	d, err := c.a.benchmarkReport(ctx, b.ID)
	if err != nil {
		return "", c.spent(ctx, b.ID), err
	}
	return facts(d), c.spent(ctx, b.ID), nil
}

func (c *Comparer) cancel(ctx context.Context, id string) {
	for _, from := range []store.BenchmarkStatus{store.BenchmarkQueued, store.BenchmarkRunning, store.BenchmarkQueued} {
		if ok, err := c.a.st.FinishBenchmark(ctx, id, from, store.BenchmarkCanceled, "canceled", c.a.now()); ok || err != nil {
			return
		}
	}
}

// spent is what the benchmark's calls cost, including those whose usage was
// lost.
func (c *Comparer) spent(ctx context.Context, id string) int64 {
	results, err := c.a.st.ListBenchmarkResults(ctx, id)
	if err != nil {
		return 0
	}
	var n int64
	for _, r := range results {
		n += r.CostNano + r.JudgeCostNano + r.ReservedNano
	}
	return n
}

// facts is the gateway's own account of a benchmark: aggregates only, never a
// row or an answer. No claim about quality is made beyond its verdict.
func facts(d benchmarkDetailDTO) string {
	var b strings.Builder
	scoring := d.Settings.Scorer
	if d.Settings.Scorer == benchmark.ScorerJudge {
		scoring = "judge model " + d.Settings.JudgeModel
	}
	verdict := d.Report.Verdict
	// A run that did not finish proves nothing.
	if d.Status != string(store.BenchmarkDone) {
		verdict = benchmark.NoClearWinner + " (the benchmark did not finish: " + d.Status + " " + d.StopReason + ")"
	}
	fmt.Fprintf(&b, "Model comparison, benchmark %s\nSamples: dataset %q version %d, %d rows, %d compared\nScoring: %s\nVerdict: %s\n",
		d.ID, d.DatasetName, d.DatasetVersion, len(d.Report.Rows), d.Report.ComparedRows, scoring, verdict)
	for _, m := range d.Report.Models {
		quality := "none"
		if m.Quality != nil {
			quality = fmt.Sprintf("%.2f", *m.Quality)
		}
		current := ""
		if m.Current {
			current = " (current)"
		}
		fmt.Fprintf(&b, "- %s%s: quality %s, cost $%.6f, average latency %d ms, %d answered, %d errors\n",
			m.Model, current, quality, m.CostUSD, m.LatencyAvgMS, m.Answered, m.Errors)
	}
	fmt.Fprintf(&b, "Estimated before running: $%.6f. No model was changed.\n", d.EstimateUSD)
	return b.String()
}
