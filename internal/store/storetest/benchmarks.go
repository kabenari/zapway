package storetest

import (
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func benchmarkStore(t *testing.T, e *env) {
	b := e.base()
	d := must(e.s.CreateDataset(e.ctx, store.Dataset{OrgID: b.org.ID, TeamID: b.team.ID, Name: "set", CreatedBy: b.user.ID}))
	run := must(e.s.CreateBenchmark(e.ctx, store.Benchmark{OrgID: b.org.ID, TeamID: b.team.ID, DatasetID: d.ID, DatasetVersion: 1,
		KeyID: "key", CreatedBy: b.user.ID, Settings: "v1:settings", CostCapNano: 100, EstimateNano: 10}, 2, 3))
	eq(t, "cells", len(must(e.s.ListBenchmarkResults(e.ctx, run.ID))), 6)

	now := time.Now()
	eq(t, "claimed", must(e.s.ClaimBenchmark(e.ctx, run.ID, now, now.Add(time.Minute))), true)
	eq(t, "claimed twice", must(e.s.ClaimBenchmark(e.ctx, run.ID, now, now.Add(time.Minute))), false)
	eq(t, "runnable while leased", len(must(e.s.ListRunnableBenchmarks(e.ctx, now))), 0)
	later := now.Add(2 * time.Minute)
	eq(t, "runnable after the lease", len(must(e.s.ListRunnableBenchmarks(e.ctx, later))), 1)
	eq(t, "claimed after the lease", must(e.s.ClaimBenchmark(e.ctx, run.ID, later, later.Add(time.Minute))), true)
	eq(t, "extended", must(e.s.ExtendBenchmarkLease(e.ctx, run.ID, later.Add(time.Hour))), true)

	eq(t, "started", must(e.s.StartBenchmarkResult(e.ctx, run.ID, 0, 0, 7)), true)
	eq(t, "started twice", must(e.s.StartBenchmarkResult(e.ctx, run.ID, 0, 0, 7)), false)
	r := store.BenchmarkResult{BenchmarkID: run.ID, Status: store.ResultDone, Answer: "v1:answer", ScoreMilli: 1000,
		CostNano: 5, JudgeCostNano: 1, PromptTokens: 2, CompletionTokens: 3, LatencyMilli: 4}
	ok(e.s.SaveBenchmarkResult(e.ctx, r))
	eq(t, "saved", must(e.s.ListBenchmarkResults(e.ctx, run.ID))[0], r)
	eq(t, "unscored", must(e.s.ListBenchmarkResults(e.ctx, run.ID))[1].ScoreMilli, -1)

	ok(e.s.SetBenchmarkAnswer(e.ctx, run.ID, 0, 0, "v2:answer"))
	ok(e.s.SetBenchmarkSettings(e.ctx, run.ID, "v2:settings"))
	eq(t, "answer", must(e.s.ListAllBenchmarkResults(e.ctx))[0].Answer, "v2:answer")
	eq(t, "settings", must(e.s.ListAllBenchmarks(e.ctx))[0].Settings, "v2:settings")

	ok(e.s.ReleaseBenchmark(e.ctx, run.ID))
	eq(t, "released", must(e.s.GetBenchmark(e.ctx, run.ID)).Status, store.BenchmarkQueued)
	eq(t, "cancelled", must(e.s.FinishBenchmark(e.ctx, run.ID, store.BenchmarkQueued, store.BenchmarkCanceled, "", now)), true)
	eq(t, "finished twice", must(e.s.FinishBenchmark(e.ctx, run.ID, store.BenchmarkQueued, store.BenchmarkDone, "", now)), false)

	ok(e.s.DeleteDataset(e.ctx, d.ID))
	eq(t, "runs left", len(must(e.s.ListBenchmarks(e.ctx, b.org.ID))), 0)
	eq(t, "cells left", len(must(e.s.ListAllBenchmarkResults(e.ctx))), 0)
	wantErr(t, e.s.DeleteBenchmark(e.ctx, run.ID), store.ErrNotFound)
}
