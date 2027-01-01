package store

import (
	"context"
	"time"
)

// PrefixBenchmark starts a benchmark id.
const PrefixBenchmark = "bench"

// BenchmarkStatus is where a benchmark run is.
type BenchmarkStatus string

// Benchmark statuses. The last four are final.
const (
	BenchmarkQueued   BenchmarkStatus = "queued"
	BenchmarkRunning  BenchmarkStatus = "running"
	BenchmarkDone     BenchmarkStatus = "done"
	BenchmarkPartial  BenchmarkStatus = "partial"
	BenchmarkFailed   BenchmarkStatus = "failed"
	BenchmarkCanceled BenchmarkStatus = "canceled"
)

// Result statuses: one dataset row for one model. Scoring means the answer and
// its cost are stored and the judge has not answered yet.
const (
	ResultPending     = "pending"
	ResultRunning     = "running"
	ResultScoring     = "scoring"
	ResultDone        = "done"
	ResultError       = "error"
	ResultInterrupted = "interrupted"
)

// Benchmark is one run (WI-77). Settings is ciphertext. Money is nano-USD.
type Benchmark struct {
	ID, OrgID, TeamID, DatasetID string
	DatasetVersion               int
	KeyID, CreatedBy             string
	Status                       BenchmarkStatus
	StopReason, Settings         string
	CostCapNano, EstimateNano    int64
	LeaseUntil, CreatedAt        time.Time
	StartedAt, FinishedAt        time.Time
}

// BenchmarkResult is one cell of a run. Answer is ciphertext. ScoreMilli is
// the score times 1000, or -1 when there is none. ReservedNano is money that a
// call not yet accounted for may have cost.
type BenchmarkResult struct {
	BenchmarkID                                  string
	Row, Model                                   int
	Status, Answer                               string
	ScoreMilli                                   int
	ErrorCode                                    string
	ReservedNano, CostNano, JudgeCostNano        int64
	PromptTokens, CompletionTokens, LatencyMilli int
}

// Benchmarks keeps benchmark runs and their results. Writes emit no change
// signal, and nothing here can reach a model, key or config.
type Benchmarks interface {
	// CreateBenchmark stores a queued run with rows x models pending results.
	CreateBenchmark(ctx context.Context, b Benchmark, rows, models int) (Benchmark, error)
	GetBenchmark(ctx context.Context, id string) (Benchmark, error)
	ListBenchmarks(ctx context.Context, orgID string) ([]Benchmark, error)
	DeleteBenchmark(ctx context.Context, id string) error
	// ListRunnableBenchmarks returns queued runs and running runs whose lease
	// ran out, oldest first.
	ListRunnableBenchmarks(ctx context.Context, now time.Time) ([]Benchmark, error)
	// ClaimBenchmark takes a runnable run and reports whether this call did.
	ClaimBenchmark(ctx context.Context, id string, now, leaseUntil time.Time) (bool, error)
	// ExtendBenchmarkLease reports false when the run is no longer running.
	ExtendBenchmarkLease(ctx context.Context, id string, until time.Time) (bool, error)
	// ReleaseBenchmark returns a running run to the queue.
	ReleaseBenchmark(ctx context.Context, id string) error
	// FinishBenchmark ends a run still in status from and reports whether this
	// call did.
	FinishBenchmark(ctx context.Context, id string, from, to BenchmarkStatus, reason string, at time.Time) (bool, error)
	ListBenchmarkResults(ctx context.Context, benchmarkID string) ([]BenchmarkResult, error)
	// StartBenchmarkResult moves a pending cell to running and reports whether
	// this call did. Only the winner may send it.
	StartBenchmarkResult(ctx context.Context, benchmarkID string, row, model int, reservedNano int64) (bool, error)
	SaveBenchmarkResult(ctx context.Context, r BenchmarkResult) error
	// ListAllBenchmarks, ListAllBenchmarkResults and the setters serve key
	// rotation.
	ListAllBenchmarks(ctx context.Context) ([]Benchmark, error)
	ListAllBenchmarkResults(ctx context.Context) ([]BenchmarkResult, error)
	SetBenchmarkSettings(ctx context.Context, id, settings string) error
	SetBenchmarkAnswer(ctx context.Context, benchmarkID string, row, model int, answer string) error
}
