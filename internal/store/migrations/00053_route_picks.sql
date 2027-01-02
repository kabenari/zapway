-- +goose Up
-- How a smart config routed each request (WI-88). It holds no request text.
-- Times are Unix ms.
CREATE TABLE route_picks (
    id                    TEXT             PRIMARY KEY,
    org_id                TEXT             NOT NULL,
    created_at            BIGINT           NOT NULL,
    trace_id              TEXT             NOT NULL DEFAULT '',
    config_id             TEXT             NOT NULL,
    key_id                TEXT             NOT NULL,
    team_id               TEXT             NOT NULL DEFAULT '',
    reason                TEXT             NOT NULL,
    kind                  TEXT             NOT NULL DEFAULT '',
    kind_confidence       DOUBLE PRECISION NOT NULL DEFAULT 0,
    difficulty            TEXT             NOT NULL DEFAULT '',
    difficulty_confidence DOUBLE PRECISION NOT NULL DEFAULT 0,
    target                TEXT             NOT NULL,
    provider              TEXT             NOT NULL DEFAULT '',
    model                 TEXT             NOT NULL DEFAULT '',
    label_model           TEXT             NOT NULL DEFAULT '',
    label_cost_nanousd    BIGINT           NOT NULL DEFAULT 0,
    label_ms              BIGINT           NOT NULL DEFAULT 0
);
CREATE INDEX route_picks_by_config ON route_picks (org_id, config_id, created_at);
CREATE INDEX route_picks_by_time ON route_picks (created_at);

-- +goose Down
DROP TABLE route_picks;
