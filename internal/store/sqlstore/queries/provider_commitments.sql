-- name: UpsertProviderCommitment :one
INSERT INTO provider_commitments (provider_id, kind, amount_nanousd, used_before_nanousd, starts_at, ends_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (provider_id) DO UPDATE SET
    kind                = excluded.kind,
    amount_nanousd      = excluded.amount_nanousd,
    used_before_nanousd = excluded.used_before_nanousd,
    starts_at           = excluded.starts_at,
    ends_at             = excluded.ends_at,
    updated_at          = excluded.updated_at
RETURNING *;

-- name: GetProviderCommitment :one
SELECT * FROM provider_commitments WHERE provider_id = ?;

-- name: ListProviderCommitments :many
SELECT * FROM provider_commitments ORDER BY provider_id;

-- name: DeleteProviderCommitment :execrows
DELETE FROM provider_commitments WHERE provider_id = ?;
