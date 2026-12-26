-- +goose Up
-- One row per alert already sent: a budget threshold in one period. reset_at is
-- the end of that period in Unix ms, 0 for a total budget. There are no foreign
-- keys: the scope is polymorphic, and ids are never reused.
CREATE TABLE budget_alerts (
    scope_type TEXT    NOT NULL,
    scope_id   TEXT    NOT NULL,
    period     TEXT    NOT NULL,
    reset_at   BIGINT  NOT NULL,
    threshold  INTEGER NOT NULL,
    fired_at   BIGINT  NOT NULL,
    PRIMARY KEY (scope_type, scope_id, period, reset_at, threshold)
);

-- +goose Down
DROP TABLE budget_alerts;
