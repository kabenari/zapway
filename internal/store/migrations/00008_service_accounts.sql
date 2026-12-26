-- +goose Up
-- Service accounts are non-human identities owned by a team. They are not
-- users: there is no password or role, so they cannot sign in. created_by is a
-- record only and has no foreign key, so it never ties the account to a person.
CREATE TABLE service_accounts (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES orgs (id),
    team_id    TEXT NOT NULL REFERENCES teams (id),
    name       TEXT NOT NULL,
    disabled   BOOLEAN NOT NULL DEFAULT FALSE,
    created_by TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    UNIQUE (org_id, name)
);

CREATE INDEX idx_service_accounts_team ON service_accounts (team_id);

ALTER TABLE virtual_keys ADD COLUMN service_account_id TEXT REFERENCES service_accounts (id);

CREATE INDEX idx_virtual_keys_service_account ON virtual_keys (service_account_id);

-- +goose Down
DROP INDEX idx_virtual_keys_service_account;
ALTER TABLE virtual_keys DROP COLUMN service_account_id;
DROP TABLE service_accounts;
