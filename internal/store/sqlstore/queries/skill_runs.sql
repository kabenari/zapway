-- name: CreateSkillRun :exec
INSERT INTO skill_runs (
    id, org_id, skill_id, skill_version, key_id, model, created_by, org_wide, source, trigger_id, status, input,
    fresh, max_steps, max_tokens, max_seconds, cost_cap_nano, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?, ?);

-- name: GetSkillRun :one
SELECT * FROM skill_runs WHERE id = ?;

-- name: ListSkillRuns :many
SELECT * FROM skill_runs WHERE org_id = ? ORDER BY created_at DESC, id LIMIT ?;

-- name: ListAllSkillRuns :many
SELECT * FROM skill_runs ORDER BY id;

-- name: ListRunnableSkillRuns :many
SELECT * FROM skill_runs WHERE status = 'queued' OR (status = 'running' AND lease_until < sqlc.arg(now))
ORDER BY created_at, id LIMIT 100;

-- name: CountUnfinishedSkillRuns :one
SELECT COUNT(*) FROM skill_runs WHERE org_id = ? AND status IN ('queued', 'running');

-- name: ClaimSkillRun :execrows
UPDATE skill_runs SET status = 'running', lease_until = sqlc.arg(lease_until), started_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status = 'queued';

-- name: ExtendSkillRunLease :execrows
UPDATE skill_runs SET lease_until = ? WHERE id = ? AND status = 'running';

-- name: ReleaseSkillRun :execrows
UPDATE skill_runs SET status = 'queued', lease_until = 0 WHERE id = ? AND status = 'running';

-- name: SaveSkillRunUsage :execrows
UPDATE skill_runs SET cost_nano = ?, reserved_nano = ?, prompt_tokens = ?, completion_tokens = ?, cache_key = ? WHERE id = ?;

-- name: FinishSkillRun :execrows
UPDATE skill_runs SET status = sqlc.arg(to_status), stop_reason = sqlc.arg(stop_reason), output = sqlc.arg(output),
    cached_from = sqlc.arg(cached_from), finished_at = sqlc.arg(finished_at), lease_until = 0
WHERE id = sqlc.arg(id) AND status = sqlc.arg(from_status);

-- name: ListCachedSkillRuns :many
SELECT * FROM skill_runs WHERE org_id = ? AND cache_key = ? AND status = 'done' AND cached_from = '' AND finished_at >= ?
ORDER BY finished_at DESC, id LIMIT 20;

-- name: DeleteSkillRun :execrows
DELETE FROM skill_runs WHERE id = ?;

-- name: PurgeSkillRuns :execrows
DELETE FROM skill_runs WHERE finished_at > 0 AND finished_at < ?;

-- name: SetSkillRunContent :execrows
UPDATE skill_runs SET input = ?, output = ? WHERE id = ?;

-- name: SaveSkillRunStep :exec
INSERT INTO skill_run_steps (run_id, seq, kind, name, status, detail, cost_nano, prompt_tokens, completion_tokens, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (run_id, seq) DO UPDATE SET status = excluded.status, detail = excluded.detail, cost_nano = excluded.cost_nano,
    prompt_tokens = excluded.prompt_tokens, completion_tokens = excluded.completion_tokens;

-- name: ListSkillRunSteps :many
SELECT * FROM skill_run_steps WHERE run_id = ? ORDER BY seq;

-- name: ListAllSkillRunSteps :many
SELECT * FROM skill_run_steps ORDER BY run_id, seq;
