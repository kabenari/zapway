-- +goose Up
-- The last good copy of each advisory source (WI-49), cut down to the entries
-- naming one of the gateway's own components. fetched_at is when that copy was
-- downloaded, attempted_at the last try; both Unix ms, 0 for never.
CREATE TABLE advisory_feeds (
    source          TEXT PRIMARY KEY,
    fetched_at      BIGINT NOT NULL DEFAULT 0,
    attempted_at    BIGINT NOT NULL DEFAULT 0,
    components_hash TEXT NOT NULL DEFAULT '',
    error           TEXT NOT NULL DEFAULT '',
    advisories      TEXT NOT NULL DEFAULT '[]'
);

-- +goose Down
DROP TABLE advisory_feeds;
