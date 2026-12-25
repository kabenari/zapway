-- +goose Up
CREATE TABLE virtual_keys (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES orgs (id),
    name       TEXT NOT NULL,
    key_hash   TEXT NOT NULL UNIQUE,
    key_prefix TEXT NOT NULL,
    user_id    TEXT REFERENCES users (id),
    team_id    TEXT REFERENCES teams (id),
    config_id  TEXT REFERENCES configs (id),
    metadata   TEXT NOT NULL DEFAULT '{}',
    disabled   BOOLEAN NOT NULL DEFAULT FALSE,
    expires_at BIGINT NOT NULL DEFAULT 0,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);

CREATE INDEX idx_virtual_keys_org ON virtual_keys (org_id);
CREATE INDEX idx_virtual_keys_team ON virtual_keys (team_id);
CREATE INDEX idx_virtual_keys_user ON virtual_keys (user_id);
CREATE INDEX idx_virtual_keys_config ON virtual_keys (config_id);

-- scope_type is org|team|key. The scope is polymorphic, so there is no foreign
-- key; the store deletes a scope's rows in the same transaction as the scope.
CREATE TABLE policies (
    id         TEXT PRIMARY KEY,
    scope_type TEXT NOT NULL,
    scope_id   TEXT NOT NULL,
    body       TEXT NOT NULL DEFAULT '{}',
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    UNIQUE (scope_type, scope_id)
);

-- period is daily|weekly|monthly|total. Money is nano-USD (1e-9 USD).
CREATE TABLE budgets (
    id            TEXT PRIMARY KEY,
    scope_type    TEXT NOT NULL,
    scope_id      TEXT NOT NULL,
    period        TEXT NOT NULL,
    limit_nanousd BIGINT NOT NULL,
    spent_nanousd BIGINT NOT NULL DEFAULT 0,
    reset_at      BIGINT NOT NULL DEFAULT 0,
    created_at    BIGINT NOT NULL,
    updated_at    BIGINT NOT NULL,
    UNIQUE (scope_type, scope_id, period)
);

-- +goose Down
DROP TABLE budgets;
DROP TABLE policies;
DROP TABLE virtual_keys;
