-- name: CreateGuardrail :one
INSERT INTO guardrails (id, org_id, name, template, rules, enabled, created_at, updated_at, check_config, secret)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetGuardrail :one
SELECT * FROM guardrails WHERE id = ?;

-- name: ListGuardrails :many
SELECT * FROM guardrails ORDER BY created_at, id;

-- name: UpdateGuardrail :one
UPDATE guardrails SET name = ?, rules = ?, enabled = ?, updated_at = ?, check_config = ?, secret = ?
WHERE id = ?
RETURNING *;

-- name: DeleteGuardrail :execrows
DELETE FROM guardrails WHERE id = ?;

-- name: ListGuardrailTargets :many
SELECT * FROM guardrail_targets ORDER BY guardrail_id, scope, scope_id;

-- name: CreateGuardrailTarget :exec
INSERT INTO guardrail_targets (guardrail_id, scope, scope_id) VALUES (?, ?, ?);

-- name: DeleteGuardrailTargets :exec
DELETE FROM guardrail_targets WHERE guardrail_id = ?;

-- name: DeleteGuardrailTargetsForScope :exec
DELETE FROM guardrail_targets WHERE scope = ? AND scope_id = ?;

-- name: AddGuardrailHit :exec
INSERT INTO guardrail_hits (guardrail_id, hour, direction, verdict, requests)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (guardrail_id, hour, direction, verdict)
DO UPDATE SET requests = guardrail_hits.requests + excluded.requests;

-- name: ListGuardrailHits :many
SELECT * FROM guardrail_hits WHERE guardrail_id = ? AND hour >= ? ORDER BY hour, direction, verdict;

-- name: SumGuardrailHits :many
SELECT h.guardrail_id, CAST(SUM(h.requests) AS BIGINT) AS requests
FROM guardrail_hits AS h JOIN guardrails AS g ON g.id = h.guardrail_id
WHERE g.org_id = ? AND h.hour >= ? AND h.verdict <> 'failed'
GROUP BY h.guardrail_id;

-- name: DeleteGuardrailHits :exec
DELETE FROM guardrail_hits WHERE guardrail_id = ?;

-- name: DeleteGuardrailHitsBefore :exec
DELETE FROM guardrail_hits WHERE hour < ?;
