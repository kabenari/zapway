-- name: AppendAuditEvent :one
INSERT INTO audit_events (id, ts, actor_type, actor_id, action, resource_type, resource_id, detail, ip)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListAuditEvents :many
SELECT * FROM audit_events
WHERE ts >= sqlc.arg(since)
  AND ts < sqlc.arg(until)
  AND (sqlc.arg(actor_id) = '' OR actor_id = sqlc.arg(actor_id))
  AND (sqlc.arg(action) = '' OR action = sqlc.arg(action))
ORDER BY ts DESC, id DESC
LIMIT sqlc.arg(max_rows);
