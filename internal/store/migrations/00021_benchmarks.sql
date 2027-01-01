-- +goose Up
-- Benchmarks (WI-77). settings and answer are ciphertext. One result row is one
-- dataset row sent to one model; it leaves 'pending' exactly once, so a restart
-- never sends it again. Money is nano-USD.
CREATE TABLE benchmarks (
    id              TEXT   PRIMARY KEY,
    org_id          TEXT   NOT NULL REFERENCES orgs (id),
    team_id         TEXT   NOT NULL,
    dataset_id      TEXT   NOT NULL REFERENCES datasets (id) ON DELETE CASCADE,
    dataset_version BIGINT NOT NULL,
    key_id          TEXT   NOT NULL,
    created_by      TEXT   NOT NULL,
    status          TEXT   NOT NULL,
    stop_reason     TEXT   NOT NULL DEFAULT '',
    settings        TEXT   NOT NULL,
    cost_cap_nano   BIGINT NOT NULL,
    estimate_nano   BIGINT NOT NULL,
    lease_until     BIGINT NOT NULL DEFAULT 0,
    created_at      BIGINT NOT NULL,
    started_at      BIGINT NOT NULL DEFAULT 0,
    finished_at     BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX benchmarks_org ON benchmarks (org_id, created_at);
CREATE INDEX benchmarks_status ON benchmarks (status);

CREATE TABLE benchmark_results (
    benchmark_id      TEXT   NOT NULL REFERENCES benchmarks (id) ON DELETE CASCADE,
    row_index         BIGINT NOT NULL,
    model_index       BIGINT NOT NULL,
    status            TEXT   NOT NULL,
    answer            TEXT   NOT NULL DEFAULT '',
    score_milli       BIGINT NOT NULL DEFAULT -1,
    error_code        TEXT   NOT NULL DEFAULT '',
    reserved_nano     BIGINT NOT NULL DEFAULT 0,
    cost_nano         BIGINT NOT NULL DEFAULT 0,
    judge_cost_nano   BIGINT NOT NULL DEFAULT 0,
    prompt_tokens     BIGINT NOT NULL DEFAULT 0,
    completion_tokens BIGINT NOT NULL DEFAULT 0,
    latency_ms        BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (benchmark_id, row_index, model_index)
);

-- +goose Down
DROP TABLE benchmark_results;
DROP TABLE benchmarks;
