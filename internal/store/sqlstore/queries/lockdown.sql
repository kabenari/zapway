-- name: GetUserSecurity :one
SELECT * FROM user_security WHERE user_id = ?;

-- name: ListUserSecurity :many
SELECT * FROM user_security ORDER BY user_id;

-- name: SaveTOTP :exec
INSERT INTO user_security (user_id, totp_secret, totp_enabled, totp_last_step, totp_failures, sessions_ended_at)
VALUES (sqlc.arg(user_id), sqlc.arg(totp_secret), sqlc.arg(totp_enabled), 0, 0, 0)
ON CONFLICT (user_id) DO UPDATE SET
    totp_secret = excluded.totp_secret, totp_enabled = excluded.totp_enabled,
    totp_last_step = 0, totp_failures = 0;

-- name: CountTOTPAttempt :execrows
UPDATE user_security SET totp_failures = totp_failures + 1
WHERE user_id = sqlc.arg(user_id) AND totp_failures < sqlc.arg(max_failures);

-- name: UseTOTPStep :execrows
UPDATE user_security SET totp_last_step = sqlc.arg(step), totp_failures = 0
WHERE user_id = sqlc.arg(user_id) AND totp_last_step < sqlc.arg(step);

-- name: ResetTOTPFailures :exec
UPDATE user_security SET totp_failures = 0 WHERE user_id = ?;

-- name: EndUserSessions :exec
INSERT INTO user_security (user_id, sessions_ended_at) VALUES (?, ?)
ON CONFLICT (user_id) DO UPDATE SET sessions_ended_at = excluded.sessions_ended_at;

-- name: AddRecoveryCode :exec
INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?);

-- name: DeleteRecoveryCodes :exec
DELETE FROM recovery_codes WHERE user_id = ?;

-- name: UseRecoveryCode :execrows
DELETE FROM recovery_codes WHERE user_id = ? AND code_hash = ?;

-- name: CountRecoveryCodes :one
SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?;

-- name: AddPasswordReset :exec
INSERT INTO password_resets (token_hash, user_id, expires_at) VALUES (?, ?, ?);

-- name: DeletePasswordResets :exec
DELETE FROM password_resets WHERE user_id = sqlc.arg(user_id) OR expires_at <= sqlc.arg(now);

-- name: GetPasswordReset :one
SELECT * FROM password_resets WHERE token_hash = ?;

-- name: TakePasswordReset :execrows
DELETE FROM password_resets WHERE token_hash = sqlc.arg(token_hash) AND expires_at > sqlc.arg(now);

-- name: SaveKeySources :exec
INSERT INTO key_sources (key_id, sources) VALUES (?, ?)
ON CONFLICT (key_id) DO UPDATE SET sources = excluded.sources;

-- name: DeleteKeySources :exec
DELETE FROM key_sources WHERE key_id = ?;

-- name: ListKeySources :many
SELECT * FROM key_sources ORDER BY key_id;

-- name: ClaimFindingAlert :execrows
UPDATE security_findings SET alerted_at = sqlc.arg(at)
WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id) AND alerted_at = 0 AND status = 'open';

-- name: ReleaseFindingAlert :exec
UPDATE security_findings SET alerted_at = 0 WHERE org_id = ? AND id = ?;
