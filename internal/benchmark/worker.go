package benchmark

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/telemetry"
)

// Gateway is what a benchmark needs from the data plane. *dataplane.Gateway
// satisfies it. Nothing in it writes configuration.
type Gateway interface {
	RunAsKey(ctx context.Context, w http.ResponseWriter, r dataplane.JobRequest) (telemetry.Event, error)
	BenchmarkKey(keyID, teamID string) error
	BenchmarkPrice(keyID, teamID, model string) (pricing.Rates, error)
	// LabelForBenchmark asks a decision model one /v1/decisions request as
	// the key, with no time limit but timeout.
	LabelForBenchmark(ctx context.Context, keyID, traceID string, body []byte, timeout time.Duration) (int, []byte, telemetry.Event, error)
}

// Store is what the worker reads and writes: benchmarks, and the rows of one
// dataset version.
type Store interface {
	store.Benchmarks
	GetDatasetVersion(ctx context.Context, datasetID string, number int) (store.DatasetVersion, error)
}

// Config configures the worker. Without Store, Cipher or Gateway nothing runs.
// Zero values of the rest mean the default.
type Config struct {
	Store   Store
	Cipher  *secrets.Cipher
	Gateway Gateway
	Workers int           // runs at once; default 2
	Poll    time.Duration // how often the queue is read; default 1s
	Lease   time.Duration // how long a silent worker keeps a run; default 1m
	Timeout time.Duration // one call, where the config sets none; default 5m
	// MaxWait caps one wait on a rate limit; default 1m.
	MaxWait time.Duration
	Logger  *slog.Logger
	Now     func() time.Time // tests only
}

// rateRetries is how many times one cell waits on a rate limit before the run
// stops as partial.
const rateRetries = 10

// Runner runs queued benchmarks.
type Runner struct {
	c Config

	mu         sync.Mutex
	running    map[string]bool
	stop, kill context.CancelFunc
	loop, work sync.WaitGroup
}

// New returns a Runner. Call Start to run queued benchmarks.
func New(c Config) *Runner {
	if c.Workers <= 0 {
		c.Workers = 2
	}
	if c.Poll <= 0 {
		c.Poll = time.Second
	}
	if c.Lease <= 0 {
		c.Lease = time.Minute
	}
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Minute
	}
	if c.MaxWait <= 0 {
		c.MaxWait = time.Minute
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return &Runner{c: c, running: map[string]bool{}}
}

// Start begins taking queued runs.
func (r *Runner) Start(ctx context.Context) {
	if r.c.Store == nil || r.c.Cipher == nil || r.c.Gateway == nil {
		return
	}
	loopCtx, stop := context.WithCancel(ctx)
	callCtx, kill := context.WithCancel(ctx)
	r.stop, r.kill = stop, kill
	r.loop.Add(1)
	go func() {
		defer r.loop.Done()
		t := time.NewTicker(r.c.Poll)
		defer t.Stop()
		for {
			r.tick(loopCtx, callCtx)
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Stop starts no more calls and waits for those in flight until ctx ends, then
// cancels them. Unfinished runs go back to the queue.
func (r *Runner) Stop(ctx context.Context) {
	if r.stop == nil {
		return
	}
	r.stop()
	r.loop.Wait()
	done := make(chan struct{})
	go func() { r.work.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		r.kill()
		<-done
	}
	r.kill()
}

func (r *Runner) tick(ctx, callCtx context.Context) {
	now := r.c.Now()
	runs, err := r.c.Store.ListRunnableBenchmarks(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			r.c.Logger.Error("benchmark queue could not be read", "error", err.Error())
		}
		return
	}
	for _, b := range runs {
		r.mu.Lock()
		skip := r.running[b.ID] || len(r.running) >= r.c.Workers
		r.mu.Unlock()
		if skip {
			continue
		}
		ok, err := r.c.Store.ClaimBenchmark(ctx, b.ID, now, now.Add(r.c.Lease))
		if err != nil || !ok {
			continue
		}
		r.mu.Lock()
		r.running[b.ID] = true
		r.mu.Unlock()
		r.work.Add(1)
		go func() {
			defer r.work.Done()
			defer func() {
				r.mu.Lock()
				delete(r.running, b.ID)
				r.mu.Unlock()
			}()
			if err := r.run(ctx, callCtx, b); err != nil {
				// The lease runs out and another pass resumes the run.
				r.c.Logger.Error("benchmark stopped", "benchmark_id", b.ID, "error", err.Error())
			}
		}()
	}
}

// halt ends a run early with a reason.
type halt struct{ reason string }

func (h halt) Error() string { return h.reason }

// errLeave stops working on a run without ending it: the gateway is stopping,
// or the run was cancelled.
var errLeave = errors.New("leave")

// run works through a claimed run, one call at a time, every model for a row
// before the next row, so that a partial run compares the same rows.
func (r *Runner) run(ctx, callCtx context.Context, b store.Benchmark) error {
	// What happened must be recorded even while the gateway stops.
	record := context.WithoutCancel(ctx)
	finish := func(status store.BenchmarkStatus, reason string) error {
		_, err := r.c.Store.FinishBenchmark(record, b.ID, store.BenchmarkRunning, status, reason, r.c.Now())
		return err
	}

	var lost atomic.Bool
	beat := make(chan struct{})
	defer close(beat)
	go func() {
		t := time.NewTicker(r.c.Lease / 3)
		defer t.Stop()
		for {
			select {
			case <-beat:
				return
			case <-t.C:
				ok, err := r.c.Store.ExtendBenchmarkLease(record, b.ID, r.c.Now().Add(r.c.Lease))
				if err == nil && !ok {
					lost.Store(true)
				}
			}
		}
	}()

	s, rows, err := r.open(record, b)
	if err != nil {
		r.c.Logger.Error("benchmark could not be read", "benchmark_id", b.ID, "error", err.Error())
		return finish(store.BenchmarkFailed, "unreadable")
	}
	results, err := r.c.Store.ListBenchmarkResults(record, b.ID)
	if err != nil {
		return err
	}
	// A cell still in flight belongs to a process that died. It is never sent
	// again: what it may have cost stays reserved against the cap.
	var spent int64
	for i, c := range results {
		switch c.Status {
		case store.ResultRunning:
			c.Status, c.ErrorCode = store.ResultInterrupted, "interrupted"
		case store.ResultScoring:
			c.Status, c.ErrorCode = store.ResultDone, "judge_interrupted"
		default:
			spent += c.CostNano + c.JudgeCostNano + c.ReservedNano
			continue
		}
		if err := r.c.Store.SaveBenchmarkResult(record, c); err != nil {
			return err
		}
		results[i] = c
		spent += c.CostNano + c.JudgeCostNano + c.ReservedNano
	}

	run := &attempt{r: r, b: b, s: s, spent: spent, ctx: ctx, callCtx: callCtx, record: record, lost: &lost}
	for i := range results {
		c := results[i]
		if c.Status != store.ResultPending || c.Row >= len(rows) || c.Model >= s.columns() {
			continue
		}
		var h halt
		var err error
		if c.Model == len(s.Models) {
			err = run.label(rows[c.Row], c)
		} else {
			err = run.cell(rows[c.Row], c)
		}
		switch {
		case errors.Is(err, errLeave):
			return r.c.Store.ReleaseBenchmark(record, b.ID)
		case errors.As(err, &h):
			// A cap or budget stop is always partial; another reason with no
			// answer at all is a failure.
			status, err := r.outcome(record, b.ID, len(s.Models))
			if err != nil {
				return err
			}
			if status != store.BenchmarkFailed || h.reason == "cost_cap" || h.reason == "budget" {
				status = store.BenchmarkPartial
			}
			return finish(status, h.reason)
		case err != nil:
			return err
		}
	}
	status, err := r.outcome(record, b.ID, len(s.Models))
	if err != nil {
		return err
	}
	reason := ""
	switch status {
	case store.BenchmarkPartial:
		reason = "interrupted"
	case store.BenchmarkFailed:
		reason = "all_calls_failed"
	}
	return finish(status, reason)
}

// outcome is what a run that stopped here amounts to: failed without a single
// answer, partial with cells missing, else done.
// A label's result is not a model's answer.
func (r *Runner) outcome(ctx context.Context, id string, models int) (store.BenchmarkStatus, error) {
	results, err := r.c.Store.ListBenchmarkResults(ctx, id)
	if err != nil {
		return "", err
	}
	answered, missing := false, false
	for _, c := range results {
		switch c.Status {
		case store.ResultDone:
			answered = answered || c.Model < models
		case store.ResultError:
		default:
			missing = true
		}
	}
	switch {
	case !answered:
		return store.BenchmarkFailed, nil
	case missing:
		return store.BenchmarkPartial, nil
	}
	return store.BenchmarkDone, nil
}

func (r *Runner) open(ctx context.Context, b store.Benchmark) (Settings, []datasets.Row, error) {
	var s Settings
	plain, err := r.c.Cipher.Open(b.Settings, Label(b.ID))
	if err == nil {
		err = json.Unmarshal(plain, &s)
	}
	if err != nil {
		return s, nil, fmt.Errorf("settings: %w", err)
	}
	v, err := r.c.Store.GetDatasetVersion(ctx, b.DatasetID, b.DatasetVersion)
	if err != nil {
		return s, nil, err
	}
	rows, err := datasets.Open(r.c.Cipher, v.Rows, datasets.Label(b.DatasetID, b.DatasetVersion))
	return s, rows, err
}

// attempt is one process's pass over a run.
type attempt struct {
	r                    *Runner
	b                    store.Benchmark
	s                    Settings
	spent                int64
	ctx, callCtx, record context.Context
	lost                 *atomic.Bool
}

// reply is the answer the data plane wrote.
type reply struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *reply) Header() http.Header         { return w.header }
func (w *reply) WriteHeader(status int)      { w.status = status }
func (w *reply) Write(b []byte) (int, error) { return w.body.Write(b) }

func (w *reply) text() string {
	var v struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(w.body.Bytes(), &v) != nil || len(v.Choices) == 0 || v.Choices[0].Message.Content == nil {
		return ""
	}
	return *v.Choices[0].Message.Content
}

// fatal are refusals that every later call would get too.
var fatal = map[string]bool{"invalid_api_key": true, "key_limits_missing": true, "zero_retention": true,
	"policy_invalid": true, "model_unpriced": true, "model_denied": true, "model_not_allowed": true}

// call sends one body as the run's key, waiting out rate limits. A halt means
// nothing was sent upstream and no later call would fare better.
func (a *attempt) call(body []byte) (*reply, telemetry.Event, error) {
	for try := 0; ; try++ {
		out := &reply{header: http.Header{}, status: http.StatusOK}
		ev, err := a.r.c.Gateway.RunAsKey(a.callCtx, out, dataplane.JobRequest{Endpoint: "/v1/chat/completions",
			KeyID: a.b.KeyID, TraceID: rand.Text(), Header: http.Header{"Content-Type": {"application/json"}},
			Body: body, Timeout: a.r.c.Timeout, Source: dataplane.SourceBenchmark})
		if err != nil {
			return out, ev, err
		}
		if ev.UsageSource != telemetry.UsageNone || out.status < 300 {
			return out, ev, nil
		}
		switch {
		case ev.LimitRejected && ev.ErrorKind == "insufficient_quota":
			return out, ev, halt{"budget"}
		case fatal[ev.ErrorKind]:
			return out, ev, halt{ev.ErrorKind}
		case out.status != http.StatusTooManyRequests:
			return out, ev, nil
		case try >= rateRetries:
			return out, ev, halt{"rate_limited"}
		}
		wait := time.Second
		if n, err := strconv.Atoi(out.header.Get("Retry-After")); err == nil && n > 0 {
			wait = time.Duration(n) * time.Second
		}
		select {
		case <-time.After(min(wait, a.r.c.MaxWait)):
		case <-a.ctx.Done():
			return out, ev, errLeave
		}
		if a.lost.Load() {
			return out, ev, errLeave
		}
	}
}

// cell sends one row to one model and records what came back. The cell leaves
// pending before anything is sent, so no other pass can send it too.
func (a *attempt) cell(row datasets.Row, c store.BenchmarkResult) error {
	if a.ctx.Err() != nil || a.lost.Load() {
		return errLeave
	}
	running, err := a.r.c.Store.ExtendBenchmarkLease(a.record, a.b.ID, a.r.c.Now().Add(a.r.c.Lease))
	if err != nil {
		return err
	}
	if !running {
		return errLeave // cancelled or deleted
	}
	gw := a.r.c.Gateway
	model := a.s.Models[c.Model]
	// The price and the key's rules of now, not of when the run was queued.
	price := func(m string) (pricing.Rates, error) {
		rates, err := gw.BenchmarkPrice(a.b.KeyID, a.b.TeamID, m)
		var no *dataplane.BenchmarkRefusal
		if errors.As(err, &no) {
			return rates, halt{no.Code}
		}
		return rates, err
	}
	rates, err := price(model)
	if err != nil {
		return err
	}
	worst := a.s.worstCall(rates, row)
	var judge pricing.Rates
	var judgeBound int64
	if a.s.Scorer == ScorerJudge {
		if judge, err = price(a.s.JudgeModel); err != nil {
			return err
		}
		judgeBound = a.s.worstJudge(judge, row, min(4*a.s.MaxOutputTokens, maxAnswer))
	}
	if a.spent+worst+judgeBound > a.b.CostCapNano {
		return halt{"cost_cap"}
	}
	body, err := a.s.requestBody(model, row)
	if err != nil {
		return err
	}
	won, err := a.r.c.Store.StartBenchmarkResult(a.record, a.b.ID, c.Row, c.Model, worst)
	if err != nil || !won {
		return err
	}
	// unsent returns the cell to the queue: nothing went upstream.
	unsent := func(cause error) error {
		c.Status, c.ReservedNano = store.ResultPending, 0
		if err := a.r.c.Store.SaveBenchmarkResult(a.record, c); err != nil {
			return err
		}
		return cause
	}
	out, ev, err := a.call(body)
	var h halt
	switch {
	case errors.As(err, &h), errors.Is(err, errLeave):
		return unsent(err)
	case err != nil:
		return err
	}
	ok := out.status < 300 && ev.Outcome == telemetry.OutcomeOK
	if !ok && a.callCtx.Err() != nil {
		return errLeave // cut off by shutdown: stays running, then interrupted
	}
	c.Status, c.ReservedNano, c.CostNano = store.ResultDone, 0, ev.CostNanoUSD
	c.PromptTokens, c.CompletionTokens = ev.Usage.PromptTokens, ev.Usage.CompletionTokens
	c.LatencyMilli = int(ev.Latency.Milliseconds())
	a.spent += c.CostNano
	if !ok {
		c.Status, c.ErrorCode = store.ResultError, ev.ErrorKind
		if c.ErrorCode == "" {
			c.ErrorCode = "failed"
		}
		return a.r.c.Store.SaveBenchmarkResult(a.record, c)
	}
	answer := out.text()
	if len(answer) > maxAnswer {
		answer = strings.ToValidUTF8(answer[:maxAnswer], "")
	}
	if c.Answer, err = a.r.c.Cipher.Seal([]byte(answer), Label(a.b.ID, c.Row, c.Model)); err != nil {
		return err
	}
	if a.s.Scorer != ScorerJudge {
		c.ScoreMilli = a.s.score(row, answer)
		return a.r.c.Store.SaveBenchmarkResult(a.record, c)
	}
	return a.judge(row, answer, judge, c)
}

// judge asks the judge model for a score. The answer and its cost are stored
// first, so a crash here loses only the score.
func (a *attempt) judge(row datasets.Row, answer string, rates pricing.Rates, c store.BenchmarkResult) error {
	unscored := func(code string) error {
		c.Status, c.ErrorCode, c.ReservedNano = store.ResultDone, code, 0
		return a.r.c.Store.SaveBenchmarkResult(a.record, c)
	}
	worst := a.s.worstJudge(rates, row, len(answer))
	if a.spent+worst > a.b.CostCapNano {
		if err := unscored("cost_cap"); err != nil {
			return err
		}
		return halt{"cost_cap"}
	}
	msgs, err := a.s.judgeMessages(row, answer)
	if err != nil {
		return err
	}
	body, err := json.Marshal(chatBody{Model: a.s.JudgeModel, Messages: msgs, MaxTokens: judgeMaxOutput})
	if err != nil {
		return err
	}
	c.Status, c.ReservedNano = store.ResultScoring, worst
	if err := a.r.c.Store.SaveBenchmarkResult(a.record, c); err != nil {
		return err
	}
	out, ev, err := a.call(body)
	var h halt
	switch {
	case errors.As(err, &h):
		if err := unscored(h.reason); err != nil {
			return err
		}
		return h
	case errors.Is(err, errLeave):
		return err
	case err != nil:
		return unscored("judge_failed")
	}
	if out.status >= 300 && a.callCtx.Err() != nil {
		return errLeave
	}
	c.JudgeCostNano = ev.CostNanoUSD
	a.spent += c.JudgeCostNano
	if out.status >= 300 || ev.Outcome != telemetry.OutcomeOK {
		return unscored("judge_failed")
	}
	if c.ScoreMilli = judgeScore(out.text()); c.ScoreMilli < 0 {
		return unscored("judge_unreadable")
	}
	return unscored("")
}

// label asks what a row is, once per decision model until one answers, and
// records it as the row's last result. A row the local rules keep in is not
// sent, as a live request would not be.
func (a *attempt) label(row datasets.Row, c store.BenchmarkResult) error {
	if a.ctx.Err() != nil || a.lost.Load() {
		return errLeave
	}
	running, err := a.r.c.Store.ExtendBenchmarkLease(a.record, a.b.ID, a.r.c.Now().Add(a.r.c.Lease))
	if err != nil {
		return err
	}
	if !running {
		return errLeave
	}
	text, send := a.s.labelText(row)
	sm := a.s.Smart
	var models []string
	var worst int64
	for _, m := range []string{sm.Model, sm.Backup} {
		if !send || m == "" {
			continue
		}
		rates, err := a.r.c.Gateway.BenchmarkPrice(a.b.KeyID, a.b.TeamID, m)
		var no *dataplane.BenchmarkRefusal
		if errors.As(err, &no) {
			return halt{no.Code}
		}
		if err != nil {
			return err
		}
		models = append(models, m)
		worst += cost(rates, a.s.labelBound(row), labelOutput)
	}
	if a.spent+worst > a.b.CostCapNano {
		return halt{"cost_cap"}
	}
	won, err := a.r.c.Store.StartBenchmarkResult(a.record, a.b.ID, c.Row, c.Model, worst)
	if err != nil || !won {
		return err
	}
	got := label{Private: !send}
	c.Status, c.ReservedNano, c.ErrorCode = store.ResultDone, 0, ""
	for _, m := range models {
		body, err := ask.Body(m, text, sm.Answers)
		if err != nil {
			return err
		}
		status, reply, ev, err := a.r.c.Gateway.LabelForBenchmark(a.callCtx, a.b.KeyID, rand.Text(), body, a.r.c.Timeout)
		if err != nil {
			return err
		}
		c.CostNano += ev.CostNanoUSD
		a.spent += ev.CostNanoUSD
		c.LatencyMilli += int(ev.Latency.Milliseconds())
		c.PromptTokens += ev.Usage.PromptTokens
		c.CompletionTokens += ev.Usage.CompletionTokens
		var resp canonical.DecisionResponse
		if status == http.StatusOK && json.Unmarshal(reply, &resp) == nil && len(resp.Answers) == 2 {
			var ok1, ok2 bool
			got.Difficulty, got.DifficultyConfidence, ok1 = ask.Read(resp.Answers[0], sm.Answers.Difficulty)
			got.Kind, got.KindConfidence, ok2 = ask.Read(resp.Answers[1], sm.Answers.Kinds)
			if ok1 && ok2 {
				c.Status, c.ErrorCode = store.ResultDone, ""
				break
			}
		}
		if a.callCtx.Err() != nil {
			return errLeave
		}
		c.Status, c.ErrorCode, got = store.ResultError, ev.ErrorKind, label{}
		if c.ErrorCode == "" {
			c.ErrorCode = "failed"
		}
	}
	plain, err := json.Marshal(got)
	if err != nil {
		return err
	}
	if c.Answer, err = a.r.c.Cipher.Seal(plain, Label(a.b.ID, c.Row, c.Model)); err != nil {
		return err
	}
	return a.r.c.Store.SaveBenchmarkResult(a.record, c)
}
