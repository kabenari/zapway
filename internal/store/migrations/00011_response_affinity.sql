-- +goose Up
-- Which target and credential hold a stored /v1/responses reply, per virtual
-- key (D2). No bodies. There are no foreign keys: ids are never reused, and
-- rows expire.
CREATE TABLE response_affinity (
    key_id        TEXT   NOT NULL,
    response_id   TEXT   NOT NULL,
    org_id        TEXT   NOT NULL,
    provider_id   TEXT   NOT NULL,
    credential_id TEXT   NOT NULL,
    slug          TEXT   NOT NULL,
    tokens        BIGINT NOT NULL,
    expires_at    BIGINT NOT NULL,
    PRIMARY KEY (key_id, response_id)
);
CREATE INDEX response_affinity_expires ON response_affinity (expires_at);

-- +goose Down
DROP TABLE response_affinity;
