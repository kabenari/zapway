-- name: UpsertProviderLimit :one
INSERT INTO provider_limits (scope_id, provider_id, credential_id, rpm, tpm, budget_nanousd, budget_period,
    budget_epoch, spent_nanousd, reset_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (scope_id) DO UPDATE SET rpm = excluded.rpm, tpm = excluded.tpm,
    budget_nanousd = excluded.budget_nanousd, budget_period = excluded.budget_period,
    budget_epoch = excluded.budget_epoch, spent_nanousd = excluded.spent_nanousd,
    reset_at = excluded.reset_at, updated_at = excluded.updated_at
RETURNING *;

-- name: GetProviderLimit :one
SELECT * FROM provider_limits WHERE scope_id = ?;

-- name: ListProviderLimits :many
SELECT * FROM provider_limits ORDER BY scope_id;

-- name: DeleteProviderLimit :exec
DELETE FROM provider_limits WHERE scope_id = ?;

-- name: UpdateProviderSpend :exec
UPDATE provider_limits SET spent_nanousd = ?, reset_at = ? WHERE scope_id = ? AND budget_epoch = ?;
