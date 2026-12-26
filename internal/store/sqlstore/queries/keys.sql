-- name: CreateVirtualKey :one
INSERT INTO virtual_keys (id, org_id, name, key_hash, key_prefix, user_id, team_id, config_id, metadata, disabled, expires_at, created_at, updated_at, service_account_id, policy_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetVirtualKey :one
SELECT * FROM virtual_keys WHERE id = ?;

-- name: GetVirtualKeyByHash :one
SELECT * FROM virtual_keys WHERE key_hash = ?;

-- name: ListVirtualKeys :many
SELECT * FROM virtual_keys WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateVirtualKey :one
UPDATE virtual_keys
SET name = ?, key_hash = ?, key_prefix = ?, user_id = ?, team_id = ?, config_id = ?, metadata = ?, disabled = ?, expires_at = ?, updated_at = ?, policy_id = ?
WHERE id = ?
RETURNING *;

-- name: DeleteVirtualKey :execrows
DELETE FROM virtual_keys WHERE id = ?;

-- name: UpsertPolicy :one
INSERT INTO policies (id, scope_type, scope_id, body, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (scope_type, scope_id) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at
RETURNING *;

-- name: GetPolicy :one
SELECT * FROM policies WHERE scope_type = ? AND scope_id = ?;

-- name: ListPolicies :many
SELECT * FROM policies ORDER BY created_at, id;

-- name: DeletePolicy :execrows
DELETE FROM policies WHERE scope_type = ? AND scope_id = ?;

-- name: DeletePoliciesForScope :exec
DELETE FROM policies WHERE scope_type = ? AND scope_id = ?;

-- name: UpsertBudget :one
INSERT INTO budgets (id, scope_type, scope_id, period, limit_nanousd, spent_nanousd, reset_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (scope_type, scope_id, period) DO UPDATE SET limit_nanousd = excluded.limit_nanousd, updated_at = excluded.updated_at
RETURNING *;

-- name: GetBudget :one
SELECT * FROM budgets WHERE scope_type = ? AND scope_id = ? AND period = ?;

-- name: ListBudgets :many
SELECT * FROM budgets ORDER BY created_at, id;

-- name: DeleteBudget :execrows
DELETE FROM budgets WHERE scope_type = ? AND scope_id = ? AND period = ?;

-- name: DeleteBudgetsForScope :exec
DELETE FROM budgets WHERE scope_type = ? AND scope_id = ?;

-- name: UpdateBudgetSpend :execrows
UPDATE budgets SET spent_nanousd = ?, reset_at = ? WHERE scope_type = ? AND scope_id = ? AND period = ?;
