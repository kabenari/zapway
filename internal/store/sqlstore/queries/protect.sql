-- name: ListKeyProtections :many
SELECT * FROM key_protection ORDER BY key_id;

-- name: SetKeyExempt :exec
INSERT INTO key_protection (key_id, exempt) VALUES (sqlc.arg(key_id), sqlc.arg(exempt))
ON CONFLICT (key_id) DO UPDATE SET exempt = excluded.exempt;

-- name: EnsureKeyProtection :exec
INSERT INTO key_protection (key_id) VALUES (sqlc.arg(key_id)) ON CONFLICT (key_id) DO NOTHING;

-- name: PauseKey :execrows
UPDATE key_protection SET paused_at = sqlc.arg(at), reason = sqlc.arg(reason)
WHERE key_id = sqlc.arg(key_id) AND paused_at = 0 AND exempt = 0 AND quiet_until <= sqlc.arg(at);

-- name: RecordWouldPause :execrows
UPDATE key_protection SET would_pause_at = sqlc.arg(at), reason = sqlc.arg(reason)
WHERE key_id = sqlc.arg(key_id) AND paused_at = 0 AND exempt = 0 AND would_pause_at <= sqlc.arg(not_since);

-- name: ResumeKey :execrows
UPDATE key_protection SET paused_at = 0, reason = '', quiet_until = sqlc.arg(quiet_until)
WHERE key_id = sqlc.arg(key_id) AND paused_at <> 0;

-- name: SaveKeyAddress :exec
INSERT INTO key_addresses (key_id, address, first_seen, last_seen)
VALUES (sqlc.arg(key_id), sqlc.arg(address), sqlc.arg(at), sqlc.arg(at))
ON CONFLICT (key_id, address) DO UPDATE SET last_seen = excluded.last_seen;

-- name: ListKeyAddresses :many
SELECT * FROM key_addresses ORDER BY key_id, address;

-- name: PruneKeyAddresses :exec
DELETE FROM key_addresses WHERE last_seen < sqlc.arg(before);
