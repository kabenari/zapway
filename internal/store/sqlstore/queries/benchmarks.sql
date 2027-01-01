-- name: CreateBenchmark :exec
INSERT INTO benchmarks (id, org_id, team_id, dataset_id, dataset_version, key_id, created_by, status, settings, cost_cap_nano, estimate_nano, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?);

-- name: CreateBenchmarkResult :exec
INSERT INTO benchmark_results (benchmark_id, row_index, model_index, status) VALUES (?, ?, ?, 'pending');

-- name: GetBenchmark :one
SELECT * FROM benchmarks WHERE id = ?;

-- name: ListBenchmarks :many
SELECT * FROM benchmarks WHERE org_id = ? ORDER BY created_at DESC, id;

-- name: ListAllBenchmarks :many
SELECT * FROM benchmarks ORDER BY id;

-- name: DeleteBenchmark :execrows
DELETE FROM benchmarks WHERE id = ?;

-- name: ListRunnableBenchmarks :many
SELECT * FROM benchmarks WHERE status = 'queued' OR (status = 'running' AND lease_until < sqlc.arg(now))
ORDER BY created_at, id;

-- name: ClaimBenchmark :execrows
UPDATE benchmarks SET status = 'running', lease_until = sqlc.arg(lease_until),
    started_at = CASE WHEN started_at = 0 THEN sqlc.arg(now) ELSE started_at END
WHERE id = sqlc.arg(id) AND (status = 'queued' OR (status = 'running' AND lease_until < sqlc.arg(now)));

-- name: ExtendBenchmarkLease :execrows
UPDATE benchmarks SET lease_until = ? WHERE id = ? AND status = 'running';

-- name: ReleaseBenchmark :execrows
UPDATE benchmarks SET status = 'queued', lease_until = 0 WHERE id = ? AND status = 'running';

-- name: FinishBenchmark :execrows
UPDATE benchmarks SET status = sqlc.arg(to_status), stop_reason = sqlc.arg(stop_reason), finished_at = sqlc.arg(finished_at), lease_until = 0
WHERE id = sqlc.arg(id) AND status = sqlc.arg(from_status);

-- name: ListBenchmarkResults :many
SELECT * FROM benchmark_results WHERE benchmark_id = ? ORDER BY row_index, model_index;

-- name: ListAllBenchmarkResults :many
SELECT * FROM benchmark_results ORDER BY benchmark_id, row_index, model_index;

-- name: StartBenchmarkResult :execrows
UPDATE benchmark_results SET status = 'running', reserved_nano = ?
WHERE benchmark_id = ? AND row_index = ? AND model_index = ? AND status = 'pending';

-- name: SaveBenchmarkResult :execrows
UPDATE benchmark_results SET status = ?, answer = ?, score_milli = ?, error_code = ?, reserved_nano = ?, cost_nano = ?,
    judge_cost_nano = ?, prompt_tokens = ?, completion_tokens = ?, latency_ms = ?
WHERE benchmark_id = ? AND row_index = ? AND model_index = ?;

-- name: SetBenchmarkSettings :execrows
UPDATE benchmarks SET settings = ? WHERE id = ?;

-- name: SetBenchmarkAnswer :execrows
UPDATE benchmark_results SET answer = ? WHERE benchmark_id = ? AND row_index = ? AND model_index = ?;
