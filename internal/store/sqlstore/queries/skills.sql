-- name: CreateSkill :exec
INSERT INTO skills (id, org_id, name, owner_id, created_at) VALUES (?, ?, ?, ?, ?);

-- name: GetSkill :one
SELECT * FROM skills WHERE id = ?;

-- name: ListSkills :many
SELECT * FROM skills WHERE org_id = ? ORDER BY name;

-- name: DeleteSkill :execrows
DELETE FROM skills WHERE id = ?;

-- name: CreateSkillVersion :exec
INSERT INTO skill_versions (
    skill_id, number, author_id, description, allowed_tools, files, status, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetSkillVersion :one
SELECT * FROM skill_versions WHERE skill_id = ? AND number = ?;

-- name: ListSkillVersions :many
SELECT * FROM skill_versions WHERE skill_id = ? ORDER BY number;

-- name: ListOrgSkillVersions :many
SELECT v.skill_id, v.number, v.author_id, v.description, v.status
FROM skill_versions v JOIN skills s ON s.id = v.skill_id
WHERE s.org_id = ? ORDER BY v.skill_id, v.number;

-- name: SetSkillVersionStatus :execrows
UPDATE skill_versions SET status = sqlc.arg(new_status), note = sqlc.arg(note), decided_by = sqlc.arg(decided_by), decided_at = sqlc.arg(decided_at)
WHERE skill_id = sqlc.arg(skill_id) AND number = sqlc.arg(number) AND status = sqlc.arg(old_status);
