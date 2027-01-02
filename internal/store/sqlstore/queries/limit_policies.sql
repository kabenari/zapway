-- name: CreateLimitPolicy :one
INSERT INTO limit_policies (id, org_id, name, budget_mode, body, shared_budget_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetLimitPolicy :one
SELECT * FROM limit_policies WHERE id = ?;

-- name: ListLimitPolicies :many
SELECT * FROM limit_policies WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateLimitPolicy :one
UPDATE limit_policies SET name = ?, budget_mode = ?, body = ?, shared_budget_id = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteLimitPolicy :execrows
DELETE FROM limit_policies WHERE id = ?;

-- name: CreatePolicyRequest :one
INSERT INTO policy_requests (id, org_id, key_id, policy_id, requested_by, reason, status, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetPolicyRequest :one
SELECT * FROM policy_requests WHERE id = ?;

-- name: ListPolicyRequests :many
SELECT * FROM policy_requests WHERE org_id = ? ORDER BY created_at, id;

-- name: DecidePolicyRequest :execrows
UPDATE policy_requests SET status = ?, decided_by = ?, note = ?, decided_at = ?
WHERE id = ? AND status = 'pending';

-- name: InsertRecentRequest :exec
INSERT INTO recent_requests (id, trace_id, org_id, key_id, user_id, team_id, ts, provider, model, status, outcome, error_kind, stream, input_tokens, output_tokens, cached_tokens, cost_nanousd, latency_ms, tags, route_reason)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: PruneRecentRequests :exec
DELETE FROM recent_requests
WHERE recent_requests.key_id = sqlc.arg(of_key) AND recent_requests.id NOT IN (
    SELECT r.id FROM recent_requests AS r WHERE r.key_id = sqlc.arg(of_key) ORDER BY r.ts DESC, r.id DESC LIMIT sqlc.arg(keep)
);

-- name: DeleteRecentRequestsOfKey :exec
DELETE FROM recent_requests WHERE key_id = ?;

-- name: ListRecentRequests :many
SELECT * FROM recent_requests
WHERE org_id = sqlc.arg(org_id) AND (sqlc.arg(key_id) = '' OR key_id = sqlc.arg(key_id))
ORDER BY ts DESC, id DESC LIMIT sqlc.arg(max_rows);
