package admin

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/store"
)

// Benchmarks (WI-77) are report only: these routes write benchmark rows and
// nothing else. A benchmark is seen by administrators and members of its
// dataset's team; anyone else gets 404.

const (
	maxActiveBenchmarks = 10
	maxCostCapUSD       = 100_000
)

type benchmarkInput struct {
	DatasetID string `json:"dataset_id"`
	Version   int    `json:"version"` // 0 = the latest
	KeyID     string `json:"key_id"`
	benchmark.Settings
	CostCapUSD float64 `json:"cost_cap_usd"`
}

type benchmarkEstimateDTO struct {
	Rows      int     `json:"rows"`
	Calls     int     `json:"calls"`
	LikelyUSD float64 `json:"likely_usd"`
	WorstUSD  float64 `json:"worst_usd"`
}

type benchmarkDTO struct {
	ID             string    `json:"id"`
	TeamID         string    `json:"team_id"`
	DatasetID      string    `json:"dataset_id"`
	DatasetName    string    `json:"dataset_name"`
	DatasetVersion int       `json:"dataset_version"`
	KeyID          string    `json:"key_id"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
	Status         string    `json:"status"`
	StopReason     string    `json:"stop_reason"`
	Models         []string  `json:"models"`
	Scorer         string    `json:"scorer"`
	CostCapUSD     float64   `json:"cost_cap_usd"`
	EstimateUSD    float64   `json:"estimate_usd"`
}

type benchmarkDetailDTO struct {
	benchmarkDTO
	Settings   benchmark.Settings `json:"settings"`
	CallsDone  int                `json:"calls_done"`
	CallsTotal int                `json:"calls_total"`
	Report     benchmark.Report   `json:"report"`
}

// planned is a run that passed every check and has not been stored.
type planned struct {
	dataset  store.Dataset
	version  int
	rows     []datasets.Row
	settings benchmark.Settings
	estimate benchmark.Estimate
}

// refusal maps what the data plane would not run.
func refusal(err error) error {
	var no *dataplane.BenchmarkRefusal
	if errors.As(err, &no) {
		return apiError{Status: http.StatusBadRequest, Code: no.Code, Message: no.Message}
	}
	return err
}

// plan checks everything a run needs: the caller may read the dataset and spend
// as the key, and the key may use every model at a known price.
func (a *api) plan(ctx context.Context, in benchmarkInput) (planned, error) {
	var p planned
	d, err := a.orgDataset(ctx, a.st, in.DatasetID)
	if err != nil {
		return p, err
	}
	// orgKey reports a key that is not the caller's to use as not found.
	if _, err := a.orgKey(ctx, a.st, in.KeyID); err != nil {
		return p, err
	}
	if a.benchmarks == nil {
		return p, apiError{Status: http.StatusServiceUnavailable, Code: codeUnavailable, Message: "benchmarks are not available"}
	}
	if err := a.mayKeepRows(ctx, a.st, d.OrgID, d.TeamID); err != nil {
		return p, err
	}
	s := in.Settings
	s.Smart = nil // only a saved config says what it is
	var label pricing.Rates
	if s.SmartConfigID != "" {
		if label, err = a.smartSettings(ctx, &s, in.KeyID, d.TeamID); err != nil {
			return p, err
		}
	}
	if err := s.Normalize(); err != nil {
		return p, badRequest(err.Error())
	}
	version := in.Version
	if version == 0 {
		versions, err := a.st.ListDatasetVersions(ctx, d.ID)
		if err != nil {
			return p, mapStoreError(opRead, err)
		}
		if len(versions) == 0 {
			return p, notFound()
		}
		version = versions[len(versions)-1].Number
	}
	rows, err := a.datasetRows(ctx, d.ID, version)
	if err != nil {
		return p, err
	}
	if err := a.benchmarks.BenchmarkKey(in.KeyID, d.TeamID); err != nil {
		return p, refusal(err)
	}
	rates := make([]pricing.Rates, len(s.Models))
	for i, m := range s.Models {
		if rates[i], err = a.benchmarks.BenchmarkPrice(in.KeyID, d.TeamID, m); err != nil {
			return p, refusal(err)
		}
	}
	var judge pricing.Rates
	if s.Scorer == benchmark.ScorerJudge {
		if judge, err = a.benchmarks.BenchmarkPrice(in.KeyID, d.TeamID, s.JudgeModel); err != nil {
			return p, refusal(err)
		}
	}
	return planned{dataset: d, version: version, rows: rows, settings: s,
		estimate: benchmark.EstimateRun(s, rows, rates, judge, label)}, nil
}

// smartSettings fills a run from a smart config of the caller's org: the first
// model of each target, and the rules that pick among them. It returns the
// price of the dearer decision model.
func (a *api) smartSettings(ctx context.Context, s *benchmark.Settings, keyID, teamID string) (pricing.Rates, error) {
	var label pricing.Rates
	row, err := a.st.GetConfig(ctx, s.SmartConfigID)
	if err != nil {
		return label, mapStoreError(opRead, err)
	}
	if row.OrgID != principalFrom(ctx).User.OrgID {
		return label, notFound()
	}
	sm, slugs, err := router.SmartOf(row.Body)
	if err != nil || sm == nil {
		return label, badRequest("that config does not route by request type")
	}
	out := &benchmark.Smart{Default: sm.Default, Table: sm.Table, TimeLimitMS: int(sm.TimeLimit.Milliseconds()),
		MinConfidence: sm.MinConfidence, Model: sm.Model, Backup: sm.Backup, Answers: sm.Answers}
	s.Models = nil
	for i, t := range sm.Targets {
		if len(slugs[i]) == 0 {
			return label, badRequest("each target of that config needs a model")
		}
		target := benchmark.SmartTarget{Name: t.Name, Model: slugs[i][0]}
		if !slices.Contains(s.Models, target.Model) {
			s.Models = append(s.Models, target.Model)
		}
		if t.MaxInputTokens != nil {
			target.MaxInputTokens = *t.MaxInputTokens
		} else if i != sm.Default {
			// For the default, unset is no limit: only its config says no.
			target.MaxInputTokens = a.contextWindow(ctx, slugs[i])
		}
		out.Targets = append(out.Targets, target)
	}
	s.Smart = out
	for _, model := range []string{sm.Model, sm.Backup} {
		if model == "" {
			continue
		}
		rates, err := a.benchmarks.BenchmarkPrice(keyID, teamID, model)
		if err != nil {
			return label, refusal(err)
		}
		if rates.Cost(canonical.Usage{PromptTokens: 1000, CompletionTokens: 100}) >
			label.Cost(canonical.Usage{PromptTokens: 1000, CompletionTokens: 100}) || !label.Priced() {
			label = rates
		}
	}
	return label, nil
}

// contextWindow is the smallest input the catalogue says these models take; 0
// when it does not say for one of them.
func (a *api) contextWindow(ctx context.Context, slugs []string) int {
	least := 0
	for i, name := range slugs {
		p, m, err := a.namedModel(ctx, name)
		if err != nil {
			return 0
		}
		meta, ok := a.pricing.Meta(p.Type, m.UpstreamID)
		if !ok || meta.ContextWindow <= 0 {
			return 0
		}
		if i == 0 || meta.ContextWindow < least {
			least = meta.ContextWindow
		}
	}
	return least
}

func nanoUSD(n int64) float64 { return float64(n) / 1e9 }

func (a *api) estimateBenchmark(w http.ResponseWriter, r *http.Request) error {
	var in benchmarkInput
	if err := decodeJSON(w, r, 64<<10, &in); err != nil {
		return err
	}
	p, err := a.plan(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, benchmarkEstimateDTO{Rows: len(p.rows), Calls: p.estimate.Calls,
		LikelyUSD: nanoUSD(p.estimate.Likely), WorstUSD: nanoUSD(p.estimate.Worst)})
	return nil
}

func (a *api) createBenchmark(w http.ResponseWriter, r *http.Request) error {
	var in benchmarkInput
	if err := decodeJSON(w, r, 64<<10, &in); err != nil {
		return err
	}
	if !(in.CostCapUSD > 0) || in.CostCapUSD > maxCostCapUSD {
		return badRequest("cost_cap_usd must be more than 0 and at most 100000")
	}
	ctx := r.Context()
	p, err := a.plan(ctx, in)
	if err != nil {
		return err
	}
	b, err := a.startBenchmark(ctx, in, p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, toBenchmarkDTO(b, p.dataset.Name, p.settings))
	return nil
}

// startBenchmark stores a planned run, which the benchmark worker then takes.
func (a *api) startBenchmark(ctx context.Context, in benchmarkInput, p planned) (store.Benchmark, error) {
	var none store.Benchmark
	u := principalFrom(ctx).User
	all, err := a.st.ListBenchmarks(ctx, u.OrgID)
	if err != nil {
		return none, mapStoreError(opRead, err)
	}
	active := 0
	for _, b := range all {
		if b.Status == store.BenchmarkQueued || b.Status == store.BenchmarkRunning {
			active++
		}
	}
	if active >= maxActiveBenchmarks {
		return none, apiError{Status: http.StatusConflict, Code: "too_many_benchmarks", Message: "10 benchmarks are already queued or running; wait for one to end"}
	}
	id := store.NewID(store.PrefixBenchmark)
	plain, err := json.Marshal(p.settings)
	if err != nil {
		return none, err
	}
	sealed, err := a.cipher.Seal(plain, benchmark.Label(id))
	if err != nil {
		return none, fmt.Errorf("seal benchmark: %w", err)
	}
	b, err := a.st.CreateBenchmark(ctx, store.Benchmark{ID: id, OrgID: u.OrgID, TeamID: p.dataset.TeamID, DatasetID: p.dataset.ID,
		DatasetVersion: p.version, KeyID: in.KeyID, CreatedBy: u.ID, Settings: sealed,
		CostCapNano: int64(in.CostCapUSD * 1e9), EstimateNano: p.estimate.Likely}, len(p.rows), p.settings.Columns())
	if err != nil {
		return none, mapStoreError(opWrite, err)
	}
	return b, nil
}

func toBenchmarkDTO(b store.Benchmark, datasetName string, s benchmark.Settings) benchmarkDTO {
	return benchmarkDTO{ID: b.ID, TeamID: b.TeamID, DatasetID: b.DatasetID, DatasetName: datasetName, DatasetVersion: b.DatasetVersion,
		KeyID: b.KeyID, CreatedBy: b.CreatedBy, CreatedAt: b.CreatedAt, Status: string(b.Status), StopReason: b.StopReason,
		Models: s.Models, Scorer: s.Scorer, CostCapUSD: nanoUSD(b.CostCapNano), EstimateUSD: nanoUSD(b.EstimateNano)}
}

func (a *api) benchmarkSettings(b store.Benchmark) (benchmark.Settings, error) {
	var s benchmark.Settings
	if a.cipher == nil {
		return s, masterKeyMissing()
	}
	plain, err := a.cipher.Open(b.Settings, benchmark.Label(b.ID))
	if err != nil {
		return s, fmt.Errorf("open benchmark: %w", err)
	}
	return s, json.Unmarshal(plain, &s)
}

// orgBenchmark loads a run and reports one the caller may not read as not
// found.
func (a *api) orgBenchmark(ctx context.Context, id string) (store.Benchmark, error) {
	b, err := a.st.GetBenchmark(ctx, id)
	if err != nil {
		return store.Benchmark{}, mapStoreError(opRead, err)
	}
	mine, all, err := readableTeams(ctx, a.st)
	if err != nil {
		return store.Benchmark{}, err
	}
	if b.OrgID != principalFrom(ctx).User.OrgID || (!all && !mine[b.TeamID]) {
		return store.Benchmark{}, notFound()
	}
	return b, nil
}

// ownBenchmark is orgBenchmark for a change: only whoever started the run, or
// an administrator, may stop or delete it.
func (a *api) ownBenchmark(ctx context.Context, id string) (store.Benchmark, error) {
	b, err := a.orgBenchmark(ctx, id)
	if err != nil {
		return b, err
	}
	if u := principalFrom(ctx).User; u.Role != store.RoleAdmin && b.CreatedBy != u.ID {
		return b, forbidden("only whoever started this benchmark, or an administrator, may change it")
	}
	return b, nil
}

func (a *api) listBenchmarks(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	orgID := principalFrom(ctx).User.OrgID
	all, err := a.st.ListBenchmarks(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	mine, every, err := readableTeams(ctx, a.st)
	if err != nil {
		return err
	}
	sets, err := a.st.ListDatasets(ctx, orgID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	items := []benchmarkDTO{}
	for _, b := range all {
		if !every && !mine[b.TeamID] {
			continue
		}
		s, err := a.benchmarkSettings(b)
		if err != nil {
			return err
		}
		name := ""
		if i := slices.IndexFunc(sets, func(d store.Dataset) bool { return d.ID == b.DatasetID }); i >= 0 {
			name = sets[i].Name
		}
		items = append(items, toBenchmarkDTO(b, name, s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
	return nil
}

// benchmarkReport loads a run with its rows and opened answers.
func (a *api) benchmarkReport(ctx context.Context, id string) (benchmarkDetailDTO, error) {
	var out benchmarkDetailDTO
	b, err := a.orgBenchmark(ctx, id)
	if err != nil {
		return out, err
	}
	s, err := a.benchmarkSettings(b)
	if err != nil {
		return out, err
	}
	d, err := a.st.GetDataset(ctx, b.DatasetID)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	rows, err := a.datasetRows(ctx, b.DatasetID, b.DatasetVersion)
	if err != nil {
		return out, err
	}
	results, err := a.st.ListBenchmarkResults(ctx, b.ID)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	done := 0
	for i, c := range results {
		if c.Status == store.ResultDone || c.Status == store.ResultError {
			done++
		}
		// Money reserved for a call in flight is not yet unconfirmed.
		if c.Status != store.ResultInterrupted {
			results[i].ReservedNano = 0
		}
		if c.Answer == "" {
			continue
		}
		plain, err := a.cipher.Open(c.Answer, benchmark.Label(b.ID, c.Row, c.Model))
		if err != nil {
			return out, fmt.Errorf("open benchmark answer: %w", err)
		}
		results[i].Answer = string(plain)
	}
	return benchmarkDetailDTO{benchmarkDTO: toBenchmarkDTO(b, d.Name, s), Settings: s, CallsDone: done,
		CallsTotal: len(results), Report: benchmark.BuildReport(s, rows, results)}, nil
}

func (a *api) getBenchmark(w http.ResponseWriter, r *http.Request) error {
	out, err := a.benchmarkReport(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *api) exportBenchmark(w http.ResponseWriter, r *http.Request) error {
	b, err := a.benchmarkReport(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+b.ID+`.csv"`)
	out := csv.NewWriter(w)
	_ = out.Write([]string{"benchmark_id", "dataset", "dataset_version", "status", "verdict", "scorer", "judge_model",
		"max_output_tokens", "row", "prompt", "expected", "model", "call_status", "score", "answer", "error_code", "cost_usd", "latency_ms"})
	for i, row := range b.Report.Rows {
		for m, c := range row.Cells {
			score := ""
			if c.Score != nil {
				score = strconv.FormatFloat(*c.Score, 'f', -1, 64)
			}
			cells := []string{b.ID, b.DatasetName, strconv.Itoa(b.DatasetVersion), b.Status, b.Report.Verdict, b.Scorer,
				b.Settings.JudgeModel, strconv.Itoa(b.Settings.MaxOutputTokens), strconv.Itoa(i + 1), row.Prompt, row.Expected,
				b.Models[m], c.Status, score, c.Answer, c.ErrorCode, strconv.FormatFloat(c.CostUSD, 'f', -1, 64), strconv.Itoa(c.LatencyMS)}
			for j := range cells {
				cells[j] = csvCell(cells[j])
			}
			_ = out.Write(cells)
		}
	}
	out.Flush()
	return nil
}

func (a *api) cancelBenchmark(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	b, err := a.ownBenchmark(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	// The run may move between queued and running while this looks.
	for _, from := range []store.BenchmarkStatus{store.BenchmarkQueued, store.BenchmarkRunning, store.BenchmarkQueued} {
		ok, err := a.st.FinishBenchmark(ctx, b.ID, from, store.BenchmarkCanceled, "canceled", a.now())
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		if ok {
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
	}
	return apiError{Status: http.StatusConflict, Code: "benchmark_ended", Message: "the benchmark has already ended"}
}

func (a *api) deleteBenchmark(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	b, err := a.ownBenchmark(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.DeleteBenchmark(ctx, b.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
