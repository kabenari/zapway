-- name: CreateProvider :one
INSERT INTO providers (id, org_id, slug, type, name, base_url, settings, enabled, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetProvider :one
SELECT * FROM providers WHERE id = ?;

-- name: GetProviderBySlug :one
SELECT * FROM providers WHERE org_id = ? AND slug = ?;

-- name: ListProviders :many
SELECT * FROM providers WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateProvider :one
UPDATE providers
SET slug = ?, type = ?, name = ?, base_url = ?, settings = ?, enabled = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteProvider :execrows
DELETE FROM providers WHERE id = ?;

-- name: CreateCredential :one
INSERT INTO provider_credentials (id, provider_id, label, ciphertext, key_version, weight, enabled, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetCredential :one
SELECT * FROM provider_credentials WHERE id = ?;

-- name: ListCredentials :many
SELECT * FROM provider_credentials WHERE provider_id = ? ORDER BY created_at, id;

-- name: ListAllCredentials :many
SELECT * FROM provider_credentials ORDER BY created_at, id;

-- name: UpdateCredential :one
UPDATE provider_credentials
SET label = ?, ciphertext = ?, key_version = ?, weight = ?, enabled = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteCredential :execrows
DELETE FROM provider_credentials WHERE id = ?;

-- name: CreateModel :one
INSERT INTO models (id, provider_id, name, upstream_id, pricing_override, capabilities, enabled, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetModel :one
SELECT * FROM models WHERE id = ?;

-- name: ListModels :many
SELECT * FROM models WHERE provider_id = ? ORDER BY created_at, id;

-- name: ListAllModels :many
SELECT * FROM models ORDER BY created_at, id;

-- name: UpdateModel :one
UPDATE models
SET name = ?, upstream_id = ?, pricing_override = ?, capabilities = ?, enabled = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteModel :execrows
DELETE FROM models WHERE id = ?;

-- name: CreateConfig :one
INSERT INTO configs (id, org_id, name, body, version, created_at, updated_at)
VALUES (?, ?, ?, ?, 1, ?, ?)
RETURNING *;

-- name: GetConfig :one
SELECT * FROM configs WHERE id = ?;

-- name: ListConfigs :many
SELECT * FROM configs WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateConfig :one
UPDATE configs SET name = ?, body = ?, version = version + 1, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteConfig :execrows
DELETE FROM configs WHERE id = ?;

-- name: CreateAlias :one
INSERT INTO aliases (id, org_id, name, config_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetAlias :one
SELECT * FROM aliases WHERE id = ?;

-- name: ListAliases :many
SELECT * FROM aliases WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateAlias :one
UPDATE aliases SET name = ?, config_id = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteAlias :execrows
DELETE FROM aliases WHERE id = ?;
