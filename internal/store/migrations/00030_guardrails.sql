-- +goose Up
-- Named guardrails (WI-78). rules is a list as in a policy body. A target is
-- polymorphic, so it is removed with its owner by the store. Hits count
-- requests only and never hold text. 00022 to 00029 belong to other work.
CREATE TABLE guardrails (
    id         TEXT    PRIMARY KEY,
    org_id     TEXT    NOT NULL REFERENCES orgs (id),
    name       TEXT    NOT NULL,
    template   TEXT    NOT NULL,
    rules      TEXT    NOT NULL,
    enabled    BOOLEAN NOT NULL DEFAULT FALSE,
    created_at BIGINT  NOT NULL,
    updated_at BIGINT  NOT NULL
);

CREATE TABLE guardrail_targets (
    guardrail_id TEXT NOT NULL REFERENCES guardrails (id) ON DELETE CASCADE,
    scope        TEXT NOT NULL,
    scope_id     TEXT NOT NULL,
    PRIMARY KEY (guardrail_id, scope, scope_id)
);

CREATE INDEX idx_guardrail_targets_scope ON guardrail_targets (scope, scope_id);

-- No foreign key: a count flushed after its guardrail was deleted must not make
-- the whole batch fail. hour is unix seconds.
CREATE TABLE guardrail_hits (
    guardrail_id TEXT   NOT NULL,
    hour         BIGINT NOT NULL,
    direction    TEXT   NOT NULL,
    verdict      TEXT   NOT NULL,
    requests     BIGINT NOT NULL,
    PRIMARY KEY (guardrail_id, hour, direction, verdict)
);

CREATE INDEX idx_guardrail_hits_hour ON guardrail_hits (hour);

-- +goose Down
DROP TABLE guardrail_hits;
DROP TABLE guardrail_targets;
DROP TABLE guardrails;
