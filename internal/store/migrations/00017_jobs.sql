-- +goose Up
-- Async jobs (WI-61). request, result, webhook_url and webhook_secret hold
-- ciphertext only; request is emptied when the job ends and the whole row is
-- deleted after expires_at. There are no foreign keys: ids are never reused.
CREATE TABLE jobs (
    id               TEXT   PRIMARY KEY,
    org_id           TEXT   NOT NULL,
    key_id           TEXT   NOT NULL,
    endpoint         TEXT   NOT NULL,
    status           TEXT   NOT NULL,
    attempts         BIGINT NOT NULL DEFAULT 0,
    http_status      BIGINT NOT NULL DEFAULT 0,
    error_code       TEXT   NOT NULL DEFAULT '',
    request          TEXT   NOT NULL DEFAULT '',
    result           TEXT   NOT NULL DEFAULT '',
    webhook_url      TEXT   NOT NULL DEFAULT '',
    webhook_secret   TEXT   NOT NULL DEFAULT '',
    webhook_state    TEXT   NOT NULL DEFAULT '',
    webhook_attempts BIGINT NOT NULL DEFAULT 0,
    webhook_next_at  BIGINT NOT NULL DEFAULT 0,
    run_after        BIGINT NOT NULL DEFAULT 0,
    lease_until      BIGINT NOT NULL DEFAULT 0,
    created_at       BIGINT NOT NULL,
    finished_at      BIGINT NOT NULL DEFAULT 0,
    expires_at       BIGINT NOT NULL
);
CREATE INDEX jobs_status ON jobs (status, run_after);
CREATE INDEX jobs_key ON jobs (key_id, status);
CREATE INDEX jobs_expires ON jobs (expires_at);

-- +goose Down
DROP TABLE jobs;
