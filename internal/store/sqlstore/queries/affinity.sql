-- name: UpsertResponseAffinity :exec
INSERT INTO response_affinity (key_id, response_id, org_id, provider_id, credential_id, slug, tokens, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (key_id, response_id) DO UPDATE SET
    provider_id = excluded.provider_id, credential_id = excluded.credential_id,
    slug = excluded.slug, tokens = excluded.tokens, expires_at = excluded.expires_at;

-- name: DeleteResponseAffinity :exec
DELETE FROM response_affinity WHERE key_id = ? AND response_id = ?;

-- name: ListResponseAffinities :many
SELECT key_id, response_id, org_id, provider_id, credential_id, slug, tokens, expires_at
FROM response_affinity
WHERE expires_at > ?
ORDER BY expires_at DESC
LIMIT ?;

-- name: PruneResponseAffinities :exec
DELETE FROM response_affinity WHERE expires_at <= ?;
