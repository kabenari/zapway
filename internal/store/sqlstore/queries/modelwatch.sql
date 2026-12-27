-- name: SaveModelListing :exec
INSERT INTO model_listings (source, fingerprint, fetched_at, attempted_at, unsupported, error, models)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (source) DO UPDATE SET
    fingerprint  = excluded.fingerprint,
    fetched_at   = excluded.fetched_at,
    attempted_at = excluded.attempted_at,
    unsupported  = excluded.unsupported,
    error        = excluded.error,
    models       = excluded.models;

-- name: ListModelListings :many
SELECT * FROM model_listings ORDER BY source;

-- name: DeleteModelListing :exec
DELETE FROM model_listings WHERE source = ?;

-- name: ClaimModelAlert :execrows
INSERT INTO model_alerts (problem, stage, fired_at) VALUES (?, ?, ?)
ON CONFLICT (problem, stage) DO NOTHING;

-- name: ReleaseModelAlert :exec
DELETE FROM model_alerts WHERE problem = ? AND stage = ?;
