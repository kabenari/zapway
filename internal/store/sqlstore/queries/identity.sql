-- name: CreateOrg :one
INSERT INTO orgs (id, slug, name, created_at, updated_at)
VALUES (?, ?, ?, ?, ?)
RETURNING *;

-- name: GetOrg :one
SELECT * FROM orgs WHERE id = ?;

-- name: GetOrgBySlug :one
SELECT * FROM orgs WHERE slug = ?;

-- name: ListOrgs :many
SELECT * FROM orgs ORDER BY created_at, id;

-- name: UpdateOrg :one
UPDATE orgs SET slug = ?, name = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteOrg :execrows
DELETE FROM orgs WHERE id = ?;

-- name: CreateUser :one
INSERT INTO users (id, org_id, email, name, role, auth_source, external_id, password_hash, disabled, created_at, updated_at, last_login_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetUser :one
SELECT * FROM users WHERE id = ?;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE org_id = ? AND email = ?;

-- name: ListUsers :many
SELECT * FROM users WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateUser :one
UPDATE users
SET email = ?, name = ?, role = ?, auth_source = ?, external_id = ?, password_hash = ?, disabled = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteUser :execrows
DELETE FROM users WHERE id = ?;

-- name: TouchUserLogin :execrows
UPDATE users SET last_login_at = ? WHERE id = ?;

-- name: CreateTeam :one
INSERT INTO teams (id, org_id, slug, name, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetTeam :one
SELECT * FROM teams WHERE id = ?;

-- name: ListTeams :many
SELECT * FROM teams WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateTeam :one
UPDATE teams SET slug = ?, name = ?, updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteTeam :execrows
DELETE FROM teams WHERE id = ?;

-- name: AddTeamMember :one
INSERT INTO team_members (team_id, user_id, role, created_at)
VALUES (?, ?, ?, ?)
RETURNING *;

-- name: RemoveTeamMember :execrows
DELETE FROM team_members WHERE team_id = ? AND user_id = ?;

-- name: ListTeamMembers :many
SELECT * FROM team_members WHERE team_id = ? ORDER BY created_at, user_id;

-- name: ListUserTeams :many
SELECT t.id, t.org_id, t.slug, t.name, t.created_at, t.updated_at
FROM teams t
JOIN team_members m ON m.team_id = t.id
WHERE m.user_id = ?
ORDER BY t.created_at, t.id;

-- name: CreateServiceAccount :one
INSERT INTO service_accounts (id, org_id, team_id, name, disabled, created_by, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetServiceAccount :one
SELECT * FROM service_accounts WHERE id = ?;

-- name: ListServiceAccounts :many
SELECT * FROM service_accounts WHERE org_id = ? ORDER BY created_at, id;

-- name: UpdateServiceAccount :one
UPDATE service_accounts SET name = ?, disabled = ?, updated_at = ? WHERE id = ?
RETURNING *;

-- name: DeleteServiceAccount :execrows
DELETE FROM service_accounts WHERE id = ?;
