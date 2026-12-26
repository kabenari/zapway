-- +goose Up
-- A limit policy is a named set of limits assigned to keys (WI-65). Its limits
-- are written onto each key's own policy and budget rows, so the request path
-- reads nothing new. body holds the limits; a shared policy draws its money from
-- shared_budget_id.
CREATE TABLE limit_policies (
    id               TEXT PRIMARY KEY,
    org_id           TEXT NOT NULL REFERENCES orgs (id),
    name             TEXT NOT NULL,
    budget_mode      TEXT NOT NULL,
    body             TEXT NOT NULL DEFAULT '{}',
    shared_budget_id TEXT REFERENCES shared_budgets (id),
    created_at       BIGINT NOT NULL,
    updated_at       BIGINT NOT NULL,
    UNIQUE (org_id, name)
);

-- Every shared budget that counts all providers becomes a shared policy. It
-- states no models or rate limits, so it cannot be assigned until an admin sets
-- them. No key is changed.
INSERT INTO limit_policies (id, org_id, name, budget_mode, body, shared_budget_id, created_at, updated_at)
SELECT 'lpol_' || id, org_id, name, 'shared', '{}', id, created_at, updated_at
FROM shared_budgets WHERE provider_id IS NULL;

ALTER TABLE virtual_keys ADD COLUMN policy_id TEXT REFERENCES limit_policies (id);

CREATE INDEX idx_virtual_keys_policy ON virtual_keys (policy_id);

CREATE TABLE policy_requests (
    id           TEXT PRIMARY KEY,
    org_id       TEXT NOT NULL REFERENCES orgs (id),
    key_id       TEXT NOT NULL REFERENCES virtual_keys (id) ON DELETE CASCADE,
    policy_id    TEXT NOT NULL REFERENCES limit_policies (id) ON DELETE CASCADE,
    requested_by TEXT NOT NULL,
    reason       TEXT NOT NULL,
    status       TEXT NOT NULL,
    decided_by   TEXT NOT NULL DEFAULT '',
    note         TEXT NOT NULL DEFAULT '',
    created_at   BIGINT NOT NULL,
    decided_at   BIGINT NOT NULL DEFAULT 0
);

CREATE INDEX idx_policy_requests_key ON policy_requests (key_id);

-- The newest requests of each key, metadata only: there is no column that could
-- hold a prompt or a reply. ts is Unix milliseconds.
CREATE TABLE recent_requests (
    id            TEXT PRIMARY KEY,
    trace_id      TEXT NOT NULL,
    org_id        TEXT NOT NULL,
    key_id        TEXT NOT NULL,
    user_id       TEXT NOT NULL,
    team_id       TEXT NOT NULL,
    ts            BIGINT NOT NULL,
    provider      TEXT NOT NULL,
    model         TEXT NOT NULL,
    status        INTEGER NOT NULL,
    outcome       TEXT NOT NULL,
    error_kind    TEXT NOT NULL,
    stream        BOOLEAN NOT NULL,
    input_tokens  BIGINT NOT NULL,
    output_tokens BIGINT NOT NULL,
    cached_tokens BIGINT NOT NULL,
    cost_nanousd  BIGINT NOT NULL,
    latency_ms    BIGINT NOT NULL,
    tags          TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX idx_recent_requests_key ON recent_requests (key_id, ts);
CREATE INDEX idx_recent_requests_org ON recent_requests (org_id, ts);

ALTER TABLE usage_rollups ADD COLUMN limit_rejections BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE usage_rollups DROP COLUMN limit_rejections;
DROP TABLE recent_requests;
DROP TABLE policy_requests;
DROP INDEX idx_virtual_keys_policy;
ALTER TABLE virtual_keys DROP COLUMN policy_id;
DROP TABLE limit_policies;
