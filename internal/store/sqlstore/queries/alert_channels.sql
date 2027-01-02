-- name: CreateAlertChannel :one
INSERT INTO alert_channels (id, org_id, name, type, config, secret, kinds, team_ids, enabled, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetAlertChannel :one
SELECT * FROM alert_channels WHERE id = ?;

-- name: ListAlertChannels :many
SELECT * FROM alert_channels ORDER BY created_at, id;

-- name: UpdateAlertChannel :one
UPDATE alert_channels SET name = ?, config = ?, secret = ?, kinds = ?, team_ids = ?, enabled = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteAlertChannel :execrows
DELETE FROM alert_channels WHERE id = ?;

-- name: InsertAlertEvent :execrows
INSERT INTO alert_events (id, org_id, team_id, kind, event_key, dedup, title, text, severity, data, state, created_at, seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (org_id, dedup) DO NOTHING;

-- name: InsertAlertDelivery :execrows
INSERT INTO alert_deliveries (id, event_id, phase, channel_id, channel_name, channel_type, status, next_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (event_id, phase, channel_id) DO NOTHING;

-- name: GetAlertEvent :one
SELECT * FROM alert_events WHERE id = ?;

-- name: TouchAlertEvent :exec
UPDATE alert_events SET seen_at = sqlc.arg(seen)
WHERE org_id = sqlc.arg(org_id) AND dedup = sqlc.arg(dedup) AND state = 'open' AND seen_at <= sqlc.arg(before);

-- name: ListOpenAlertEvents :many
SELECT * FROM alert_events WHERE state = 'open' ORDER BY created_at, id;

-- name: ResolveAlertEvent :execrows
UPDATE alert_events SET state = 'resolved', resolved_at = sqlc.arg(at), dedup = id
WHERE id = sqlc.arg(id) AND state = 'open' AND seen_at <= sqlc.arg(seen_before);

-- name: ListAlertEventDeliveries :many
SELECT * FROM alert_deliveries WHERE event_id = ? ORDER BY created_at, id;

-- name: DueAlertChannels :many
SELECT DISTINCT channel_id FROM alert_deliveries
WHERE status = 'pending' AND next_at <= sqlc.arg(now) AND lease_until <= sqlc.arg(now)
ORDER BY channel_id;

-- name: DueAlertDeliveries :many
SELECT * FROM alert_deliveries d
WHERE d.status = 'pending' AND d.channel_id = sqlc.arg(channel_id)
  AND d.next_at <= sqlc.arg(now) AND d.lease_until <= sqlc.arg(now)
  AND (d.phase = 'fired' OR NOT EXISTS (
      SELECT 1 FROM alert_deliveries f
      WHERE f.event_id = d.event_id AND f.channel_id = d.channel_id AND f.phase = 'fired' AND f.status = 'pending'))
ORDER BY d.created_at, d.id
LIMIT sqlc.arg(max_rows);

-- name: ClaimAlertDelivery :execrows
UPDATE alert_deliveries SET lease_until = sqlc.arg(until)
WHERE id = sqlc.arg(id) AND status = 'pending' AND next_at <= sqlc.arg(now) AND lease_until <= sqlc.arg(now);

-- name: FinishAlertDelivery :exec
UPDATE alert_deliveries SET status = ?, attempts = ?, next_at = ?, lease_until = 0, error = ?, sent_at = ?
WHERE id = ? AND status = 'pending';

-- name: DeleteAlertDelivery :exec
DELETE FROM alert_deliveries WHERE id = ?;

-- name: ListAlertHistory :many
SELECT d.*, e.kind, e.title FROM alert_deliveries d
JOIN alert_events e ON e.id = d.event_id
WHERE e.org_id = sqlc.arg(org_id)
  AND (sqlc.arg(status) = '' OR d.status = sqlc.arg(status))
  AND (sqlc.arg(channel_id) = '' OR d.channel_id = sqlc.arg(channel_id))
  AND (sqlc.arg(kind) = '' OR e.kind = sqlc.arg(kind))
  AND (d.created_at < sqlc.arg(cursor_ts) OR (d.created_at = sqlc.arg(cursor_ts) AND d.id < sqlc.arg(cursor_id)))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg(max_rows);

-- name: PruneAlertDeliveries :exec
DELETE FROM alert_deliveries WHERE event_id IN (
    SELECT e.id FROM alert_events e
    WHERE (e.state = 'once' AND e.created_at < sqlc.arg(before)) OR (e.state = 'resolved' AND e.resolved_at < sqlc.arg(before)));

-- name: PruneAlertEvents :exec
DELETE FROM alert_events
WHERE (state = 'once' AND created_at < sqlc.arg(before)) OR (state = 'resolved' AND resolved_at < sqlc.arg(before));
