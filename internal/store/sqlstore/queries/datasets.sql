-- name: CreateDataset :exec
INSERT INTO datasets (id, org_id, team_id, name, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?);

-- name: GetDataset :one
SELECT * FROM datasets WHERE id = ?;

-- name: ListDatasets :many
SELECT * FROM datasets WHERE org_id = ? ORDER BY name, id;

-- name: DeleteDataset :execrows
DELETE FROM datasets WHERE id = ?;

-- name: CreateDatasetVersion :exec
INSERT INTO dataset_versions (dataset_id, number, author_id, row_count, byte_count, sealed_rows, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetDatasetVersion :one
SELECT * FROM dataset_versions WHERE dataset_id = ? AND number = ?;

-- name: ListDatasetVersions :many
SELECT dataset_id, number, author_id, row_count, byte_count, created_at
FROM dataset_versions WHERE dataset_id = ? ORDER BY number;

-- name: ListOrgDatasetVersions :many
SELECT v.dataset_id, v.number, v.author_id, v.row_count, v.byte_count, v.created_at
FROM dataset_versions v JOIN datasets d ON d.id = v.dataset_id
WHERE d.org_id = ? ORDER BY v.dataset_id, v.number;

-- name: ListAllDatasetVersions :many
SELECT * FROM dataset_versions ORDER BY dataset_id, number;

-- name: SetDatasetVersionRows :execrows
UPDATE dataset_versions SET sealed_rows = ? WHERE dataset_id = ? AND number = ?;
