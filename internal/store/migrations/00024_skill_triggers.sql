-- +goose Up
-- When a skill runs by itself on a key (WI-70). input is ciphertext. pending
-- counts the calls not yet answered by a run; revision makes one process the
-- winner when a trigger is due. Times are milliseconds.
CREATE TABLE skill_triggers (
    id              TEXT    PRIMARY KEY,
    org_id          TEXT    NOT NULL REFERENCES orgs (id),
    skill_id        TEXT    NOT NULL REFERENCES skills (id) ON DELETE CASCADE,
    key_id          TEXT    NOT NULL,
    model           TEXT    NOT NULL,
    kind            TEXT    NOT NULL,
    every_calls     BIGINT  NOT NULL DEFAULT 0,
    every_minutes   BIGINT  NOT NULL DEFAULT 0,
    finding         TEXT    NOT NULL DEFAULT '',
    input           TEXT    NOT NULL,
    max_cost_nano   BIGINT  NOT NULL,
    min_gap_minutes BIGINT  NOT NULL,
    notify          BOOLEAN NOT NULL,
    org_wide        BOOLEAN NOT NULL,
    created_by      TEXT    NOT NULL,
    pending         BIGINT  NOT NULL DEFAULT 0,
    next_at         BIGINT  NOT NULL DEFAULT 0,
    last_run_at     BIGINT  NOT NULL DEFAULT 0,
    last_run_id     TEXT    NOT NULL DEFAULT '',
    seen            TEXT    NOT NULL DEFAULT '',
    note            TEXT    NOT NULL DEFAULT '',
    revision        BIGINT  NOT NULL DEFAULT 1,
    created_at      BIGINT  NOT NULL,
    UNIQUE (skill_id, key_id)
);
CREATE INDEX skill_triggers_key ON skill_triggers (key_id);

-- +goose Down
DROP TABLE skill_triggers;
