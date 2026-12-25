-- +goose Up
-- Dimensions are NOT NULL with '' or 0 meaning "none" and carry no foreign
-- keys, so history survives the deletion of keys, users and teams.
-- bucket_start is Unix seconds, truncated to the granularity (minute|hour|day).
-- The lat_* columns are a non-cumulative latency histogram, one column per
-- bucket so the additive upsert stays portable SQL.
CREATE TABLE usage_rollups (
    granularity    TEXT NOT NULL,
    bucket_start   BIGINT NOT NULL,
    key_id         TEXT NOT NULL DEFAULT '',
    user_id        TEXT NOT NULL DEFAULT '',
    team_id        TEXT NOT NULL DEFAULT '',
    provider       TEXT NOT NULL DEFAULT '',
    model          TEXT NOT NULL DEFAULT '',
    status         INTEGER NOT NULL DEFAULT 0,
    tag            TEXT NOT NULL DEFAULT '',
    requests       BIGINT NOT NULL DEFAULT 0,
    cache_hits     BIGINT NOT NULL DEFAULT 0,
    input_tokens   BIGINT NOT NULL DEFAULT 0,
    output_tokens  BIGINT NOT NULL DEFAULT 0,
    cached_tokens  BIGINT NOT NULL DEFAULT 0,
    cost_nanousd   BIGINT NOT NULL DEFAULT 0,
    latency_ms_sum BIGINT NOT NULL DEFAULT 0,
    lat_le_50ms    BIGINT NOT NULL DEFAULT 0,
    lat_le_100ms   BIGINT NOT NULL DEFAULT 0,
    lat_le_250ms   BIGINT NOT NULL DEFAULT 0,
    lat_le_500ms   BIGINT NOT NULL DEFAULT 0,
    lat_le_1s      BIGINT NOT NULL DEFAULT 0,
    lat_le_2500ms  BIGINT NOT NULL DEFAULT 0,
    lat_le_5s      BIGINT NOT NULL DEFAULT 0,
    lat_le_10s     BIGINT NOT NULL DEFAULT 0,
    lat_le_30s     BIGINT NOT NULL DEFAULT 0,
    lat_gt_30s     BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (granularity, bucket_start, key_id, user_id, team_id, provider, model, status, tag)
);

CREATE INDEX idx_usage_rollups_bucket ON usage_rollups (bucket_start);

-- detail must never hold secrets or request/response bodies.
CREATE TABLE audit_events (
    id            TEXT PRIMARY KEY,
    ts            BIGINT NOT NULL,
    actor_type    TEXT NOT NULL,
    actor_id      TEXT NOT NULL,
    action        TEXT NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id   TEXT NOT NULL,
    detail        TEXT NOT NULL DEFAULT '{}',
    ip            TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_audit_events_ts ON audit_events (ts);

CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at BIGINT NOT NULL
);

-- +goose Down
DROP TABLE settings;
DROP TABLE audit_events;
DROP TABLE usage_rollups;
