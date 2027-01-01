-- name: CreateTool :exec
INSERT INTO tools (
    id, org_id, name, kind, description, input_schema, method, url, auth_header, secret,
    mcp_server_id, mcp_tool, status, proposed_by, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetTool :one
SELECT * FROM tools WHERE id = ?;

-- name: ListTools :many
SELECT * FROM tools WHERE org_id = ? ORDER BY name;

-- name: ListAllTools :many
SELECT * FROM tools ORDER BY id;

-- name: UpdateTool :execrows
UPDATE tools SET description = ?, input_schema = ?, method = ?, url = ?, auth_header = ?, secret = ?,
    mcp_server_id = ?, mcp_tool = ?, status = ?, note = '', decided_by = '', decided_at = 0,
    revision = revision + 1, updated_at = ?
WHERE id = ? AND revision = ?;

-- name: SetToolStatus :execrows
UPDATE tools SET status = ?, note = ?, decided_by = ?, decided_at = ? WHERE id = ? AND revision = ?;

-- name: SetToolSecret :execrows
UPDATE tools SET secret = ? WHERE id = ?;

-- name: DeleteTool :execrows
DELETE FROM tools WHERE id = ?;
