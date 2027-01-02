-- +goose Up
-- Request types (WI-87). No table here holds request text, a hash of it, or a
-- free-form error. key_ids, policy_ids, answers and compare are JSON. Times are
-- Unix ms.
CREATE TABLE request_type_settings (
    org_id            TEXT    PRIMARY KEY REFERENCES orgs (id),
    enabled           BOOLEAN NOT NULL DEFAULT FALSE,
    model             TEXT    NOT NULL,
    backup            TEXT    NOT NULL DEFAULT '',
    pay_key_id        TEXT    NOT NULL,
    share             INTEGER NOT NULL,
    key_ids           TEXT    NOT NULL,
    policy_ids        TEXT    NOT NULL,
    daily_cap_nanousd BIGINT  NOT NULL CHECK (daily_cap_nanousd > 0),
    answers           TEXT    NOT NULL,
    compare           TEXT    NOT NULL,
    updated_at        BIGINT  NOT NULL
);

-- What labelling has spent or reserved, per org and UTC day. It is what holds
-- the daily cap over several replicas.
CREATE TABLE request_type_spend (
    org_id TEXT   NOT NULL,
    day    TEXT   NOT NULL,
    nano   BIGINT NOT NULL,
    PRIMARY KEY (org_id, day)
);

CREATE TABLE request_labels (
    id                    TEXT             PRIMARY KEY,
    org_id                TEXT             NOT NULL,
    created_at            BIGINT           NOT NULL,
    key_id                TEXT             NOT NULL,
    team_id               TEXT             NOT NULL DEFAULT '',
    service_account_id    TEXT             NOT NULL DEFAULT '',
    provider              TEXT             NOT NULL DEFAULT '',
    model                 TEXT             NOT NULL DEFAULT '',
    status                TEXT             NOT NULL,
    difficulty            TEXT             NOT NULL DEFAULT '',
    difficulty_confidence DOUBLE PRECISION NOT NULL DEFAULT 0,
    kind                  TEXT             NOT NULL DEFAULT '',
    kind_confidence       DOUBLE PRECISION NOT NULL DEFAULT 0,
    input_tokens          BIGINT           NOT NULL DEFAULT 0,
    output_tokens         BIGINT           NOT NULL DEFAULT 0,
    cost_nanousd          BIGINT           NOT NULL DEFAULT 0,
    label_model           TEXT             NOT NULL DEFAULT '',
    label_cost_nanousd    BIGINT           NOT NULL DEFAULT 0,
    label_ms              BIGINT           NOT NULL DEFAULT 0
);

CREATE INDEX idx_request_labels_org ON request_labels (org_id, created_at, id);
CREATE INDEX idx_request_labels_created ON request_labels (created_at);

-- +goose Down
DROP TABLE request_labels;
DROP TABLE request_type_spend;
DROP TABLE request_type_settings;
