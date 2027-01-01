-- name: CreateSkillTrigger :exec
INSERT INTO skill_triggers (
    id, org_id, skill_id, key_id, model, kind, every_calls, every_minutes, finding, input, max_cost_nano,
    min_gap_minutes, notify, org_wide, created_by, next_at, seen, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetSkillTrigger :one
SELECT * FROM skill_triggers WHERE id = ?;

-- name: ListSkillTriggers :many
SELECT * FROM skill_triggers ORDER BY created_at, id;

-- name: DeleteSkillTrigger :execrows
DELETE FROM skill_triggers WHERE id = ?;

-- name: AddSkillTriggerCalls :execrows
UPDATE skill_triggers SET pending = CASE
    WHEN pending + sqlc.arg(calls) > every_calls * 10 THEN every_calls * 10
    ELSE pending + sqlc.arg(calls) END
WHERE key_id = sqlc.arg(key_id) AND kind = 'calls';

-- name: ClaimSkillTrigger :execrows
UPDATE skill_triggers SET pending = pending - sqlc.arg(used), next_at = sqlc.arg(next_at), last_run_at = sqlc.arg(last_run_at),
    seen = sqlc.arg(seen), revision = revision + 1
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(revision);

-- name: NoteSkillTrigger :execrows
UPDATE skill_triggers SET note = ?, last_run_id = ? WHERE id = ?;

-- name: SetSkillTriggerInput :execrows
UPDATE skill_triggers SET input = ? WHERE id = ?;

-- name: CountUnfinishedSkillRunsFor :one
SELECT COUNT(*) FROM skill_runs WHERE skill_id = ? AND key_id = ? AND status IN ('queued', 'running');
