-- name: CreateMCPServer :one
INSERT INTO mcp_servers (
    id, org_id, slug, name, url, auth_header, secret, enabled, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING *;

-- name: GetMCPServer :one
SELECT * FROM mcp_servers WHERE id = ?;

-- name: ListMCPServers :many
SELECT * FROM mcp_servers ORDER BY org_id, slug;

-- name: UpdateMCPServer :one
UPDATE mcp_servers SET name = ?, url = ?, auth_header = ?, secret = ?, enabled = ?, updated_at = ?
WHERE id = ? RETURNING *;

-- name: DeleteMCPServer :execrows
DELETE FROM mcp_servers WHERE id = ?;

-- name: ListMCPGrants :many
SELECT * FROM mcp_grants ORDER BY key_id, server_id;

-- name: DeleteKeyMCPGrants :exec
DELETE FROM mcp_grants WHERE key_id = ?;

-- name: CreateMCPGrant :exec
INSERT INTO mcp_grants (key_id, server_id) VALUES (?, ?);
