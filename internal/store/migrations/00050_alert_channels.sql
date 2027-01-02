-- +goose Up
-- Alert channels and the alert outbox (WI-85). Times are Unix ms, 0 for never.
-- config holds nothing secret; secret is a sealed JSON map. kinds and team_ids
-- are JSON lists. History has no foreign key to channels, so it outlives a
-- deleted channel. An open lasting problem has dedup = its key + ":open";
-- resolving it makes dedup the event's own id, so it can open again.
CREATE TABLE alert_channels (
    id         TEXT    PRIMARY KEY,
    org_id     TEXT    NOT NULL REFERENCES orgs (id),
    name       TEXT    NOT NULL,
    type       TEXT    NOT NULL,
    config     TEXT    NOT NULL,
    secret     TEXT    NOT NULL DEFAULT '',
    kinds      TEXT    NOT NULL,
    team_ids   TEXT    NOT NULL,
    enabled    BOOLEAN NOT NULL DEFAULT TRUE,
    created_at BIGINT  NOT NULL,
    updated_at BIGINT  NOT NULL
);

CREATE TABLE alert_events (
    id          TEXT   PRIMARY KEY,
    org_id      TEXT   NOT NULL,
    team_id     TEXT   NOT NULL DEFAULT '',
    kind        TEXT   NOT NULL,
    event_key   TEXT   NOT NULL,
    dedup       TEXT   NOT NULL,
    title       TEXT   NOT NULL,
    text        TEXT   NOT NULL,
    severity    TEXT   NOT NULL,
    data        TEXT   NOT NULL,
    state       TEXT   NOT NULL,
    created_at  BIGINT NOT NULL,
    seen_at     BIGINT NOT NULL,
    resolved_at BIGINT NOT NULL DEFAULT 0,
    UNIQUE (org_id, dedup)
);

CREATE INDEX idx_alert_events_state ON alert_events (state);

CREATE TABLE alert_deliveries (
    id           TEXT    PRIMARY KEY,
    event_id     TEXT    NOT NULL,
    phase        TEXT    NOT NULL,
    channel_id   TEXT    NOT NULL,
    channel_name TEXT    NOT NULL,
    channel_type TEXT    NOT NULL,
    status       TEXT    NOT NULL,
    attempts     INTEGER NOT NULL DEFAULT 0,
    next_at      BIGINT  NOT NULL,
    lease_until  BIGINT  NOT NULL DEFAULT 0,
    error        TEXT    NOT NULL DEFAULT '',
    created_at   BIGINT  NOT NULL,
    sent_at      BIGINT  NOT NULL DEFAULT 0,
    UNIQUE (event_id, phase, channel_id)
);

CREATE INDEX idx_alert_deliveries_due ON alert_deliveries (status, channel_id, next_at);
CREATE INDEX idx_alert_deliveries_created ON alert_deliveries (created_at);

-- +goose Down
DROP TABLE alert_deliveries;
DROP TABLE alert_events;
DROP TABLE alert_channels;
