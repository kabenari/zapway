-- +goose Up
-- The model watch (WI-66). model_listings is the last good model list of each
-- provider and of the public retirement feed; fetched_at is when it was read,
-- attempted_at the last try, both Unix ms, 0 for never. model_alerts has one row
-- per problem stage already sent. There are no foreign keys: a source is not
-- always a provider.
CREATE TABLE model_listings (
    source       TEXT PRIMARY KEY,
    fingerprint  TEXT NOT NULL DEFAULT '',
    fetched_at   BIGINT NOT NULL DEFAULT 0,
    attempted_at BIGINT NOT NULL DEFAULT 0,
    unsupported  INTEGER NOT NULL DEFAULT 0,
    error        TEXT NOT NULL DEFAULT '',
    models       TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE model_alerts (
    problem  TEXT   NOT NULL,
    stage    TEXT   NOT NULL,
    fired_at BIGINT NOT NULL,
    PRIMARY KEY (problem, stage)
);

-- +goose Down
DROP TABLE model_alerts;
DROP TABLE model_listings;
