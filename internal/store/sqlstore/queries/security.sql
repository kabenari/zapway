-- name: UpsertSecurityFinding :exec
INSERT INTO security_findings (
    id, org_id, dedup_key, kind, severity, subject_type, subject_id, title, detail, status, first_seen, last_seen
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (org_id, dedup_key) DO UPDATE SET
    severity  = excluded.severity,
    title     = excluded.title,
    detail    = excluded.detail,
    last_seen = excluded.last_seen,
    status    = CASE WHEN security_findings.status = 'resolved' THEN 'open' ELSE security_findings.status END,
    -- A problem that comes back is reported again.
    alerted_at = CASE WHEN security_findings.status = 'resolved' THEN 0 ELSE security_findings.alerted_at END;

-- name: ListSecurityFindings :many
SELECT * FROM security_findings
WHERE org_id = sqlc.arg(org_id)
  AND (sqlc.arg(status) = '' OR status = sqlc.arg(status))
ORDER BY last_seen DESC, id
LIMIT sqlc.arg(max_rows);

-- name: GetSecurityFinding :one
SELECT * FROM security_findings WHERE org_id = ? AND id = ?;

-- name: SetSecurityFindingStatus :execrows
UPDATE security_findings SET status = ? WHERE org_id = ? AND id = ?;

-- name: ResolveSecurityFinding :exec
UPDATE security_findings SET status = 'resolved'
WHERE org_id = ? AND id = ? AND status = 'open';

-- name: PruneSecurityFindings :exec
DELETE FROM security_findings WHERE last_seen < ?;

-- name: SaveAdvisoryFeed :exec
INSERT INTO advisory_feeds (source, fetched_at, attempted_at, components_hash, error, advisories)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (source) DO UPDATE SET
    fetched_at      = excluded.fetched_at,
    attempted_at    = excluded.attempted_at,
    components_hash = excluded.components_hash,
    error           = excluded.error,
    advisories      = excluded.advisories;

-- name: ListAdvisoryFeeds :many
SELECT * FROM advisory_feeds ORDER BY source;
