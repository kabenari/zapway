-- name: CreateSharedBudget :one
INSERT INTO shared_budgets (id, org_id, name, provider_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetSharedBudget :one
SELECT * FROM shared_budgets WHERE id = ?;

-- name: ListSharedBudgets :many
SELECT * FROM shared_budgets WHERE org_id = ? ORDER BY created_at, id;

-- name: RenameSharedBudget :one
UPDATE shared_budgets SET name = ?, updated_at = ? WHERE id = ?
RETURNING *;

-- name: DeleteSharedBudget :execrows
DELETE FROM shared_budgets WHERE id = ?;

-- name: AttachSharedBudget :exec
INSERT INTO key_shared_budgets (key_id, budget_id) VALUES (?, ?);

-- name: DetachSharedBudgets :exec
DELETE FROM key_shared_budgets WHERE key_id = ?;

-- name: ListSharedBudgetAttachments :many
SELECT * FROM key_shared_budgets ORDER BY key_id, budget_id;
