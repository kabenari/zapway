-- name: CreateJob :exec
INSERT INTO jobs (
    id, org_id, key_id, endpoint, status, request, webhook_url, webhook_secret, run_after, created_at, expires_at
) VALUES (?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?);

-- name: GetJob :one
SELECT * FROM jobs WHERE id = ?;

-- name: CountActiveJobs :one
SELECT COUNT(*) FROM jobs
WHERE key_id = ? AND status IN ('queued', 'running') AND expires_at > ?;

-- name: ListQueuedJobs :many
SELECT * FROM jobs
WHERE status = 'queued' AND expires_at > sqlc.arg(now)
ORDER BY run_after, created_at, id
LIMIT sqlc.arg(max_rows);

-- name: ClaimJob :execrows
UPDATE jobs SET status = 'running', attempts = attempts + 1, lease_until = sqlc.arg(lease_until)
WHERE id = sqlc.arg(id) AND status = 'queued' AND run_after <= sqlc.arg(now) AND expires_at > sqlc.arg(now);

-- name: ExtendJobLease :execrows
UPDATE jobs SET lease_until = ? WHERE id = ? AND status = 'running';

-- name: RequeueJob :execrows
UPDATE jobs SET status = 'queued', lease_until = 0, run_after = ?, http_status = ?, error_code = ?
WHERE id = ? AND status = 'running';

-- name: FinishJob :execrows
UPDATE jobs SET
    status          = sqlc.arg(status),
    http_status     = sqlc.arg(http_status),
    error_code      = sqlc.arg(error_code),
    result          = sqlc.arg(result),
    request         = '',
    lease_until     = 0,
    finished_at     = sqlc.arg(finished_at),
    webhook_state   = CASE WHEN webhook_url = '' THEN '' ELSE 'pending' END,
    webhook_next_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND status = sqlc.arg(from_status);

-- name: InterruptStaleJobs :execrows
UPDATE jobs SET
    status          = 'failed',
    error_code      = 'interrupted',
    request         = '',
    lease_until     = 0,
    finished_at     = sqlc.arg(now),
    webhook_state   = CASE WHEN webhook_url = '' THEN '' ELSE 'pending' END,
    webhook_next_at = sqlc.arg(now)
WHERE status = 'running' AND lease_until < sqlc.arg(now);

-- name: ListDueWebhooks :many
SELECT * FROM jobs
WHERE webhook_state = 'pending' AND webhook_next_at <= sqlc.arg(now) AND expires_at > sqlc.arg(now)
ORDER BY webhook_next_at, id
LIMIT sqlc.arg(max_rows);

-- name: ClaimWebhook :execrows
UPDATE jobs SET webhook_attempts = webhook_attempts + 1, webhook_next_at = sqlc.arg(next_at)
WHERE id = sqlc.arg(id) AND webhook_state = 'pending' AND webhook_next_at <= sqlc.arg(now);

-- name: SetWebhookState :exec
UPDATE jobs SET webhook_state = ?, webhook_next_at = ? WHERE id = ?;

-- name: PurgeJobs :execrows
DELETE FROM jobs WHERE expires_at <= ?;
