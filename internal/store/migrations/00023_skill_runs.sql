-- +goose Up
-- Skill runs (WI-69). input, output and a step's detail are ciphertext.
-- reserved_nano is what a model call not yet accounted for may have cost: a run
-- found with it after a crash is never sent again. Money is nano-USD.
CREATE TABLE skill_runs (
    id                TEXT   PRIMARY KEY,
    org_id            TEXT   NOT NULL REFERENCES orgs (id),
    skill_id          TEXT   NOT NULL REFERENCES skills (id) ON DELETE CASCADE,
    skill_version     BIGINT NOT NULL,
    key_id            TEXT   NOT NULL,
    model             TEXT   NOT NULL,
    created_by        TEXT   NOT NULL,
    org_wide          BOOLEAN NOT NULL,
    source            TEXT   NOT NULL,
    trigger_id        TEXT   NOT NULL DEFAULT '',
    status            TEXT   NOT NULL,
    stop_reason       TEXT   NOT NULL DEFAULT '',
    input             TEXT   NOT NULL DEFAULT '',
    output            TEXT   NOT NULL DEFAULT '',
    cache_key         TEXT   NOT NULL DEFAULT '',
    cached_from       TEXT   NOT NULL DEFAULT '',
    fresh             BOOLEAN NOT NULL,
    max_steps         BIGINT NOT NULL,
    max_tokens        BIGINT NOT NULL,
    max_seconds       BIGINT NOT NULL,
    cost_cap_nano     BIGINT NOT NULL,
    cost_nano         BIGINT NOT NULL DEFAULT 0,
    reserved_nano     BIGINT NOT NULL DEFAULT 0,
    prompt_tokens     BIGINT NOT NULL DEFAULT 0,
    completion_tokens BIGINT NOT NULL DEFAULT 0,
    lease_until       BIGINT NOT NULL DEFAULT 0,
    created_at        BIGINT NOT NULL,
    started_at        BIGINT NOT NULL DEFAULT 0,
    finished_at       BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX skill_runs_org ON skill_runs (org_id, created_at);
CREATE INDEX skill_runs_status ON skill_runs (status);
CREATE INDEX skill_runs_cache ON skill_runs (org_id, cache_key);

CREATE TABLE skill_run_steps (
    run_id            TEXT   NOT NULL REFERENCES skill_runs (id) ON DELETE CASCADE,
    seq               BIGINT NOT NULL,
    kind              TEXT   NOT NULL,
    name              TEXT   NOT NULL,
    status            TEXT   NOT NULL,
    detail            TEXT   NOT NULL DEFAULT '',
    cost_nano         BIGINT NOT NULL DEFAULT 0,
    prompt_tokens     BIGINT NOT NULL DEFAULT 0,
    completion_tokens BIGINT NOT NULL DEFAULT 0,
    created_at        BIGINT NOT NULL,
    PRIMARY KEY (run_id, seq)
);

-- +goose Down
DROP TABLE skill_run_steps;
DROP TABLE skill_runs;
