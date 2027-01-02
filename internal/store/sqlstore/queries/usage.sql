-- name: UpsertUsageRollup :exec
INSERT INTO usage_rollups (
    granularity, bucket_start, key_id, user_id, team_id, provider, model, status, tag,
    requests, cache_hits, input_tokens, output_tokens, cached_tokens, cost_nanousd, latency_ms_sum,
    lat_le_50ms, lat_le_100ms, lat_le_250ms, lat_le_500ms, lat_le_1s,
    lat_le_2500ms, lat_le_5s, lat_le_10s, lat_le_30s, lat_gt_30s,
    limit_rejections
) VALUES (
    ?, ?, ?, ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?
)
ON CONFLICT (granularity, bucket_start, key_id, user_id, team_id, provider, model, status, tag) DO UPDATE SET
    requests       = usage_rollups.requests + excluded.requests,
    cache_hits     = usage_rollups.cache_hits + excluded.cache_hits,
    input_tokens   = usage_rollups.input_tokens + excluded.input_tokens,
    output_tokens  = usage_rollups.output_tokens + excluded.output_tokens,
    cached_tokens  = usage_rollups.cached_tokens + excluded.cached_tokens,
    cost_nanousd   = usage_rollups.cost_nanousd + excluded.cost_nanousd,
    latency_ms_sum = usage_rollups.latency_ms_sum + excluded.latency_ms_sum,
    lat_le_50ms    = usage_rollups.lat_le_50ms + excluded.lat_le_50ms,
    lat_le_100ms   = usage_rollups.lat_le_100ms + excluded.lat_le_100ms,
    lat_le_250ms   = usage_rollups.lat_le_250ms + excluded.lat_le_250ms,
    lat_le_500ms   = usage_rollups.lat_le_500ms + excluded.lat_le_500ms,
    lat_le_1s      = usage_rollups.lat_le_1s + excluded.lat_le_1s,
    lat_le_2500ms  = usage_rollups.lat_le_2500ms + excluded.lat_le_2500ms,
    lat_le_5s      = usage_rollups.lat_le_5s + excluded.lat_le_5s,
    lat_le_10s     = usage_rollups.lat_le_10s + excluded.lat_le_10s,
    lat_le_30s     = usage_rollups.lat_le_30s + excluded.lat_le_30s,
    lat_gt_30s     = usage_rollups.lat_gt_30s + excluded.lat_gt_30s,
    limit_rejections = usage_rollups.limit_rejections + excluded.limit_rejections;

-- name: ListUsageRollups :many
SELECT * FROM usage_rollups
WHERE (sqlc.arg(granularity) = '' OR granularity = sqlc.arg(granularity))
  AND bucket_start >= sqlc.arg(from_ts)
  AND bucket_start < sqlc.arg(to_ts)
ORDER BY bucket_start, granularity, key_id, user_id, team_id, provider, model, status, tag;

-- name: ListHourlyUsage :many
SELECT
    CAST(bucket_start - bucket_start % 3600 AS BIGINT) AS hour,
    key_id, provider, model, status,
    CAST(SUM(requests) AS BIGINT) AS requests,
    CAST(SUM(cost_nanousd) AS BIGINT) AS cost_nanousd
FROM usage_rollups
WHERE granularity = 'minute' AND tag = '' AND key_id <> ''
  AND bucket_start >= sqlc.arg(from_ts)
  AND bucket_start < sqlc.arg(to_ts)
GROUP BY 1, key_id, provider, model, status
ORDER BY 1, key_id, provider, model, status;

-- name: ListProviderCosts :many
SELECT
    CAST(bucket_start - bucket_start % 86400 AS BIGINT) AS day,
    key_id,
    CAST(SUM(cost_nanousd) AS BIGINT) AS cost_nanousd
FROM usage_rollups
WHERE granularity = 'minute' AND tag = ''
  AND provider = sqlc.arg(provider)
  AND bucket_start >= sqlc.arg(from_ts)
  AND bucket_start < sqlc.arg(to_ts)
GROUP BY 1, key_id
ORDER BY 1, key_id;
