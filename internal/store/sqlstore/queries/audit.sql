-- name: AppendAuditEvent :one
INSERT INTO audit_events (id, ts, actor_type, actor_id, action, resource_type, resource_id, detail, ip, org_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListAuditEvents :many
SELECT * FROM audit_events
WHERE ts >= sqlc.arg(since)
  AND ts < sqlc.arg(until)
  AND (sqlc.arg(org_id) = '' OR org_id = sqlc.arg(org_id))
  AND (sqlc.arg(actor_id) = '' OR actor_id = sqlc.arg(actor_id))
  AND (sqlc.arg(action) = '' OR action = sqlc.arg(action))
  AND (sqlc.arg(resource_type) = '' OR resource_type = sqlc.arg(resource_type))
  AND (sqlc.arg(resource_id) = '' OR resource_id = sqlc.arg(resource_id))
  AND (ts < sqlc.arg(cursor_ts) OR (ts = sqlc.arg(cursor_ts) AND id < sqlc.arg(cursor_id)))
ORDER BY ts DESC, id DESC
LIMIT sqlc.arg(max_rows);

-- name: DeleteAuditEventsBefore :exec
DELETE FROM audit_events WHERE ts < sqlc.arg(before);
