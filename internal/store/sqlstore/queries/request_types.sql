-- name: PutRequestTypeSettings :one
INSERT INTO request_type_settings (org_id, enabled, model, backup, pay_key_id, share, key_ids, policy_ids, daily_cap_nanousd, answers, compare, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (org_id) DO UPDATE SET enabled = excluded.enabled, model = excluded.model, backup = excluded.backup,
    pay_key_id = excluded.pay_key_id, share = excluded.share, key_ids = excluded.key_ids, policy_ids = excluded.policy_ids,
    daily_cap_nanousd = excluded.daily_cap_nanousd, answers = excluded.answers, compare = excluded.compare,
    updated_at = excluded.updated_at
RETURNING *;

-- name: GetRequestTypeSettings :one
SELECT * FROM request_type_settings WHERE org_id = ?;

-- name: ListRequestTypeSettings :many
SELECT * FROM request_type_settings ORDER BY org_id;

-- name: AddRequestLabel :exec
INSERT INTO request_labels (id, org_id, created_at, key_id, team_id, service_account_id, provider, model, status,
    difficulty, difficulty_confidence, kind, kind_confidence, input_tokens, output_tokens, cost_nanousd,
    label_model, label_cost_nanousd, label_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListRequestLabels :many
SELECT * FROM request_labels
WHERE org_id = sqlc.arg(org_id) AND created_at < sqlc.arg(until)
    AND (created_at > sqlc.arg(after_at) OR (created_at = sqlc.arg(after_at) AND id > sqlc.arg(after_id)))
ORDER BY created_at, id
LIMIT sqlc.arg(max);

-- name: DeleteRequestLabelsBefore :execrows
DELETE FROM request_labels WHERE created_at < ?;

-- name: DeleteRequestTypeSpendBefore :exec
DELETE FROM request_type_spend WHERE day < ?;

-- name: StartRequestTypeSpend :exec
INSERT INTO request_type_spend (org_id, day, nano) VALUES (?, ?, 0)
ON CONFLICT (org_id, day) DO NOTHING;

-- name: ReserveRequestTypeSpend :execrows
UPDATE request_type_spend SET nano = nano + sqlc.arg(amount)
WHERE org_id = sqlc.arg(org_id) AND day = sqlc.arg(day) AND nano + sqlc.arg(amount) <= sqlc.arg(cap);

-- name: SettleRequestTypeSpend :exec
UPDATE request_type_spend SET nano = nano + sqlc.arg(delta)
WHERE org_id = sqlc.arg(org_id) AND day = sqlc.arg(day);

-- name: GetRequestTypeSpend :one
SELECT nano FROM request_type_spend WHERE org_id = ? AND day = ?;

-- name: AddRoutePick :exec
INSERT INTO route_picks (id, org_id, created_at, trace_id, config_id, key_id, team_id, reason, kind, kind_confidence,
    difficulty, difficulty_confidence, target, provider, model, label_model, label_cost_nanousd, label_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListRoutePicks :many
SELECT * FROM route_picks
WHERE org_id = sqlc.arg(org_id) AND (config_id = sqlc.arg(config_id) OR CAST(sqlc.arg(any_config) AS BIGINT) = 1)
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(max);

-- name: GroupRoutePicks :many
SELECT reason, target, CAST(COUNT(*) AS BIGINT) AS picks, CAST(SUM(label_cost_nanousd) AS BIGINT) AS cost_nanousd
FROM route_picks
WHERE org_id = sqlc.arg(org_id) AND config_id = sqlc.arg(config_id)
    AND created_at >= sqlc.arg(since) AND created_at < sqlc.arg(until)
GROUP BY reason, target
ORDER BY reason, target;

-- name: CountRoutePickDelays :one
SELECT CAST(COUNT(*) AS BIGINT) AS asked, CAST(COALESCE(SUM(label_ms), 0) AS BIGINT) AS total_ms
FROM route_picks
WHERE org_id = sqlc.arg(org_id) AND config_id = sqlc.arg(config_id)
    AND created_at >= sqlc.arg(since) AND created_at < sqlc.arg(until) AND label_model <> '';

-- name: GetRoutePickDelayAt :one
SELECT label_ms FROM route_picks
WHERE org_id = sqlc.arg(org_id) AND config_id = sqlc.arg(config_id)
    AND created_at >= sqlc.arg(since) AND created_at < sqlc.arg(until) AND label_model <> ''
ORDER BY label_ms
LIMIT 1 OFFSET sqlc.arg(skip);

-- name: DeleteRoutePicksBefore :execrows
DELETE FROM route_picks WHERE created_at < ?;
