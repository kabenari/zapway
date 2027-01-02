-- +goose Up
CREATE TABLE key_protection (
    key_id         TEXT PRIMARY KEY REFERENCES virtual_keys (id) ON DELETE CASCADE,
    exempt         BIGINT NOT NULL DEFAULT 0,
    paused_at      BIGINT NOT NULL DEFAULT 0,
    would_pause_at BIGINT NOT NULL DEFAULT 0,
    reason         TEXT NOT NULL DEFAULT '',
    quiet_until    BIGINT NOT NULL DEFAULT 0
);

-- The caller networks a key has been used from, kept while auto-protect is on.
CREATE TABLE key_addresses (
    key_id     TEXT NOT NULL REFERENCES virtual_keys (id) ON DELETE CASCADE,
    address    TEXT NOT NULL,
    first_seen BIGINT NOT NULL,
    last_seen  BIGINT NOT NULL,
    PRIMARY KEY (key_id, address)
);

-- +goose Down
DROP TABLE key_addresses;
DROP TABLE key_protection;
