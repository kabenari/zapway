-- +goose Up
-- A shared budget is a named spend limit that many keys draw from. Its money is
-- in budgets with scope_type 'shared' and scope_id = this id. provider_id NULL
-- counts every provider. The foreign keys refuse deleting a budget a key uses,
-- or a provider a budget is limited to, so no limit disappears silently.
CREATE TABLE shared_budgets (
    id          TEXT PRIMARY KEY,
    org_id      TEXT NOT NULL REFERENCES orgs (id),
    name        TEXT NOT NULL,
    provider_id TEXT REFERENCES providers (id),
    created_at  BIGINT NOT NULL,
    updated_at  BIGINT NOT NULL,
    UNIQUE (org_id, name)
);

CREATE INDEX idx_shared_budgets_provider ON shared_budgets (provider_id);

CREATE TABLE key_shared_budgets (
    key_id    TEXT NOT NULL REFERENCES virtual_keys (id) ON DELETE CASCADE,
    budget_id TEXT NOT NULL REFERENCES shared_budgets (id),
    PRIMARY KEY (key_id, budget_id)
);

CREATE INDEX idx_key_shared_budgets_budget ON key_shared_budgets (budget_id);

-- +goose Down
DROP TABLE key_shared_budgets;
DROP TABLE shared_budgets;
