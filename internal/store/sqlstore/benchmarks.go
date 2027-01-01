package sqlstore

import (
	"context"
	"time"

	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/store/sqlstore/sqlcgen"
)

// Benchmarks are not part of the config snapshot: no lock, no change signal.

func benchmarkFrom(r sqlcgen.Benchmark) store.Benchmark {
	return store.Benchmark{ID: r.ID, OrgID: r.OrgID, TeamID: r.TeamID, DatasetID: r.DatasetID, DatasetVersion: int(r.DatasetVersion),
		KeyID: r.KeyID, CreatedBy: r.CreatedBy, Status: store.BenchmarkStatus(r.Status), StopReason: r.StopReason, Settings: r.Settings,
		CostCapNano: r.CostCapNano, EstimateNano: r.EstimateNano, LeaseUntil: fromMS(r.LeaseUntil), CreatedAt: fromMS(r.CreatedAt),
		StartedAt: fromMS(r.StartedAt), FinishedAt: fromMS(r.FinishedAt)}
}

func benchmarkResultFrom(r sqlcgen.BenchmarkResult) store.BenchmarkResult {
	return store.BenchmarkResult{BenchmarkID: r.BenchmarkID, Row: int(r.RowIndex), Model: int(r.ModelIndex), Status: r.Status,
		Answer: r.Answer, ScoreMilli: int(r.ScoreMilli), ErrorCode: r.ErrorCode, ReservedNano: r.ReservedNano, CostNano: r.CostNano,
		JudgeCostNano: r.JudgeCostNano, PromptTokens: int(r.PromptTokens), CompletionTokens: int(r.CompletionTokens),
		LatencyMilli: int(r.LatencyMs)}
}

// CreateBenchmark implements store.Benchmarks.
func (s *Store) CreateBenchmark(ctx context.Context, b store.Benchmark, rows, models int) (store.Benchmark, error) {
	for field, v := range map[string]string{"org_id": b.OrgID, "dataset_id": b.DatasetID, "key_id": b.KeyID, "settings": b.Settings} {
		if err := required(field, v); err != nil {
			return store.Benchmark{}, err
		}
	}
	b.ID, b.CreatedAt, b.Status = idOr(b.ID, store.PrefixBenchmark), s.now(), store.BenchmarkQueued
	// One transaction: a run is never seen with some of its cells missing.
	err := s.write(ctx, "create benchmark", false, func(q *sqlcgen.Queries) error {
		if err := q.CreateBenchmark(ctx, sqlcgen.CreateBenchmarkParams{ID: b.ID, OrgID: b.OrgID, TeamID: b.TeamID,
			DatasetID: b.DatasetID, DatasetVersion: int64(b.DatasetVersion), KeyID: b.KeyID, CreatedBy: b.CreatedBy,
			Settings: b.Settings, CostCapNano: b.CostCapNano, EstimateNano: b.EstimateNano, CreatedAt: b.CreatedAt.UnixMilli()}); err != nil {
			return err
		}
		for row := range rows {
			for m := range models {
				if err := q.CreateBenchmarkResult(ctx, sqlcgen.CreateBenchmarkResultParams{BenchmarkID: b.ID,
					RowIndex: int64(row), ModelIndex: int64(m)}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return store.Benchmark{}, err
	}
	return b, nil
}

// GetBenchmark implements store.Benchmarks.
func (s *Store) GetBenchmark(ctx context.Context, id string) (store.Benchmark, error) {
	row, err := s.r.GetBenchmark(ctx, id)
	return one(s.d, "get benchmark", row, err, benchmarkFrom)
}

// ListBenchmarks implements store.Benchmarks.
func (s *Store) ListBenchmarks(ctx context.Context, orgID string) ([]store.Benchmark, error) {
	rows, err := s.r.ListBenchmarks(ctx, orgID)
	return many(s.d, "list benchmarks", rows, err, benchmarkFrom)
}

// ListAllBenchmarks implements store.Benchmarks.
func (s *Store) ListAllBenchmarks(ctx context.Context) ([]store.Benchmark, error) {
	rows, err := s.r.ListAllBenchmarks(ctx)
	return many(s.d, "list all benchmarks", rows, err, benchmarkFrom)
}

// DeleteBenchmark implements store.Benchmarks.
func (s *Store) DeleteBenchmark(ctx context.Context, id string) error {
	n, err := s.jobRows(ctx, "delete benchmark", func(q *sqlcgen.Queries) (int64, error) { return q.DeleteBenchmark(ctx, id) })
	if err == nil && n == 0 {
		return store.ErrNotFound
	}
	return err
}

// ListRunnableBenchmarks implements store.Benchmarks.
func (s *Store) ListRunnableBenchmarks(ctx context.Context, now time.Time) ([]store.Benchmark, error) {
	rows, err := s.r.ListRunnableBenchmarks(ctx, now.UnixMilli())
	return many(s.d, "list runnable benchmarks", rows, err, benchmarkFrom)
}

func (s *Store) changed(ctx context.Context, op string, fn func(q *sqlcgen.Queries) (int64, error)) (bool, error) {
	n, err := s.jobRows(ctx, op, fn)
	return n > 0, err
}

// ClaimBenchmark implements store.Benchmarks.
func (s *Store) ClaimBenchmark(ctx context.Context, id string, now, leaseUntil time.Time) (bool, error) {
	return s.changed(ctx, "claim benchmark", func(q *sqlcgen.Queries) (int64, error) {
		return q.ClaimBenchmark(ctx, sqlcgen.ClaimBenchmarkParams{ID: id, Now: now.UnixMilli(), LeaseUntil: leaseUntil.UnixMilli()})
	})
}

// ExtendBenchmarkLease implements store.Benchmarks.
func (s *Store) ExtendBenchmarkLease(ctx context.Context, id string, until time.Time) (bool, error) {
	return s.changed(ctx, "extend benchmark lease", func(q *sqlcgen.Queries) (int64, error) {
		return q.ExtendBenchmarkLease(ctx, sqlcgen.ExtendBenchmarkLeaseParams{ID: id, LeaseUntil: until.UnixMilli()})
	})
}

// ReleaseBenchmark implements store.Benchmarks.
func (s *Store) ReleaseBenchmark(ctx context.Context, id string) error {
	_, err := s.changed(ctx, "release benchmark", func(q *sqlcgen.Queries) (int64, error) { return q.ReleaseBenchmark(ctx, id) })
	return err
}

// FinishBenchmark implements store.Benchmarks.
func (s *Store) FinishBenchmark(ctx context.Context, id string, from, to store.BenchmarkStatus, reason string, at time.Time) (bool, error) {
	return s.changed(ctx, "finish benchmark", func(q *sqlcgen.Queries) (int64, error) {
		return q.FinishBenchmark(ctx, sqlcgen.FinishBenchmarkParams{ID: id, FromStatus: string(from), ToStatus: string(to),
			StopReason: reason, FinishedAt: at.UnixMilli()})
	})
}

// ListBenchmarkResults implements store.Benchmarks.
func (s *Store) ListBenchmarkResults(ctx context.Context, benchmarkID string) ([]store.BenchmarkResult, error) {
	rows, err := s.r.ListBenchmarkResults(ctx, benchmarkID)
	return many(s.d, "list benchmark results", rows, err, benchmarkResultFrom)
}

// ListAllBenchmarkResults implements store.Benchmarks.
func (s *Store) ListAllBenchmarkResults(ctx context.Context) ([]store.BenchmarkResult, error) {
	rows, err := s.r.ListAllBenchmarkResults(ctx)
	return many(s.d, "list all benchmark results", rows, err, benchmarkResultFrom)
}

// StartBenchmarkResult implements store.Benchmarks.
func (s *Store) StartBenchmarkResult(ctx context.Context, benchmarkID string, row, model int, reservedNano int64) (bool, error) {
	return s.changed(ctx, "start benchmark result", func(q *sqlcgen.Queries) (int64, error) {
		return q.StartBenchmarkResult(ctx, sqlcgen.StartBenchmarkResultParams{BenchmarkID: benchmarkID,
			RowIndex: int64(row), ModelIndex: int64(model), ReservedNano: reservedNano})
	})
}

// SaveBenchmarkResult implements store.Benchmarks.
func (s *Store) SaveBenchmarkResult(ctx context.Context, r store.BenchmarkResult) error {
	found, err := s.changed(ctx, "save benchmark result", func(q *sqlcgen.Queries) (int64, error) {
		return q.SaveBenchmarkResult(ctx, sqlcgen.SaveBenchmarkResultParams{BenchmarkID: r.BenchmarkID,
			RowIndex: int64(r.Row), ModelIndex: int64(r.Model), Status: r.Status, Answer: r.Answer,
			ScoreMilli: int64(r.ScoreMilli), ErrorCode: r.ErrorCode, ReservedNano: r.ReservedNano, CostNano: r.CostNano,
			JudgeCostNano: r.JudgeCostNano, PromptTokens: int64(r.PromptTokens), CompletionTokens: int64(r.CompletionTokens),
			LatencyMs: int64(r.LatencyMilli)})
	})
	if err == nil && !found {
		return store.ErrNotFound
	}
	return err
}

// SetBenchmarkSettings implements store.Benchmarks.
func (s *Store) SetBenchmarkSettings(ctx context.Context, id, settings string) error {
	_, err := s.changed(ctx, "set benchmark settings", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetBenchmarkSettings(ctx, sqlcgen.SetBenchmarkSettingsParams{ID: id, Settings: settings})
	})
	return err
}

// SetBenchmarkAnswer implements store.Benchmarks.
func (s *Store) SetBenchmarkAnswer(ctx context.Context, benchmarkID string, row, model int, answer string) error {
	_, err := s.changed(ctx, "set benchmark answer", func(q *sqlcgen.Queries) (int64, error) {
		return q.SetBenchmarkAnswer(ctx, sqlcgen.SetBenchmarkAnswerParams{BenchmarkID: benchmarkID,
			RowIndex: int64(row), ModelIndex: int64(model), Answer: answer})
	})
	return err
}
