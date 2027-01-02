-- +goose Up
-- Two-step login, account recovery and per-key source addresses (WI-81).
-- totp_secret is sealed with GW_MASTER_KEY. Recovery codes and reset tokens
-- are stored as SHA-256 hashes of random values only.
CREATE TABLE user_security (
    user_id           TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    totp_secret       TEXT NOT NULL DEFAULT '',
    totp_enabled      BOOLEAN NOT NULL DEFAULT FALSE,
    totp_last_step    BIGINT NOT NULL DEFAULT 0,
    totp_failures     BIGINT NOT NULL DEFAULT 0,
    sessions_ended_at BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE recovery_codes (
    user_id   TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    PRIMARY KEY (user_id, code_hash)
);

CREATE TABLE password_resets (
    token_hash TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at BIGINT NOT NULL
);

CREATE TABLE key_sources (
    key_id  TEXT PRIMARY KEY REFERENCES virtual_keys (id) ON DELETE CASCADE,
    sources TEXT NOT NULL
);

-- Findings that exist before the upgrade are not sent again.
ALTER TABLE security_findings ADD COLUMN alerted_at BIGINT NOT NULL DEFAULT 0;
UPDATE security_findings SET alerted_at = 1;

-- +goose Down
ALTER TABLE security_findings DROP COLUMN alerted_at;
DROP TABLE key_sources;
DROP TABLE password_resets;
DROP TABLE recovery_codes;
DROP TABLE user_security;
