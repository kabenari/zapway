-- +goose Up
-- Limits on a provider, or on one of its API keys (WI-84). scope_id is the
-- provider's or the credential's id; credential_id is NULL for a whole
-- provider. 0 means no limit. budget_period is daily|weekly|monthly|total, or ''
-- without a budget. budget_epoch changes when a budget is added or its period
-- changes, so spend counted for an earlier budget is never written into it.
CREATE TABLE provider_limits (
    scope_id        TEXT PRIMARY KEY,
    provider_id     TEXT NOT NULL REFERENCES providers (id) ON DELETE CASCADE,
    credential_id   TEXT REFERENCES provider_credentials (id) ON DELETE CASCADE,
    rpm             BIGINT NOT NULL DEFAULT 0,
    tpm             BIGINT NOT NULL DEFAULT 0,
    budget_nanousd  BIGINT NOT NULL DEFAULT 0,
    budget_period   TEXT NOT NULL DEFAULT '',
    budget_epoch    BIGINT NOT NULL DEFAULT 0,
    spent_nanousd   BIGINT NOT NULL DEFAULT 0,
    reset_at        BIGINT NOT NULL DEFAULT 0,
    created_at      BIGINT NOT NULL,
    updated_at      BIGINT NOT NULL
);

CREATE INDEX idx_provider_limits_provider ON provider_limits (provider_id);
CREATE INDEX idx_provider_limits_credential ON provider_limits (credential_id);

-- +goose Down
DROP TABLE provider_limits;
