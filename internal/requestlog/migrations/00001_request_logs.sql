-- +goose Up
-- One row per traced request, partitioned by UTC day so expiry is a DROP.
CREATE TABLE request_logs (
    ts                 TIMESTAMPTZ NOT NULL,
    org_id             TEXT NOT NULL,
    trace_id           TEXT NOT NULL,
    surface            TEXT NOT NULL,
    key_id             TEXT NOT NULL,
    user_id            TEXT NOT NULL,
    team_id            TEXT NOT NULL,
    provider           TEXT NOT NULL,
    model              TEXT NOT NULL,
    stream             BOOLEAN NOT NULL,
    status             INTEGER NOT NULL,
    outcome            TEXT NOT NULL,
    error_kind         TEXT NOT NULL,
    input_tokens       BIGINT NOT NULL,
    output_tokens      BIGINT NOT NULL,
    cost_nanousd       BIGINT NOT NULL,
    priced             BOOLEAN NOT NULL,
    latency_ms         BIGINT NOT NULL,
    ttfb_ms            BIGINT NOT NULL,
    attempts           INTEGER NOT NULL,
    fallbacks          INTEGER NOT NULL,
    tags               JSONB NOT NULL,
    request_body       TEXT NOT NULL,
    response_body      TEXT NOT NULL
) PARTITION BY RANGE (ts);

CREATE INDEX request_logs_org_ts ON request_logs (org_id, ts DESC, trace_id DESC);
CREATE INDEX request_logs_trace ON request_logs (org_id, trace_id);

-- +goose Down
DROP TABLE request_logs;
