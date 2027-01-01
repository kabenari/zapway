-- +goose Up
-- Tools that skills may use (WI-68), beside the built-in ones, which are code.
-- A 'web' tool calls one fixed address; an 'mcp' tool is one tool of a
-- registered MCP server. secret is ciphertext. revision rises on every change
-- of the definition, so an approval covers exactly what was read.
CREATE TABLE tools (
    id            TEXT   PRIMARY KEY,
    org_id        TEXT   NOT NULL REFERENCES orgs (id),
    name          TEXT   NOT NULL,
    kind          TEXT   NOT NULL,
    description   TEXT   NOT NULL,
    input_schema  TEXT   NOT NULL,
    method        TEXT   NOT NULL DEFAULT '',
    url           TEXT   NOT NULL DEFAULT '',
    auth_header   TEXT   NOT NULL DEFAULT '',
    secret        TEXT   NOT NULL DEFAULT '',
    mcp_server_id TEXT   NOT NULL DEFAULT '',
    mcp_tool      TEXT   NOT NULL DEFAULT '',
    status        TEXT   NOT NULL,
    note          TEXT   NOT NULL DEFAULT '',
    proposed_by   TEXT   NOT NULL,
    decided_by    TEXT   NOT NULL DEFAULT '',
    revision      BIGINT NOT NULL DEFAULT 1,
    created_at    BIGINT NOT NULL,
    updated_at    BIGINT NOT NULL,
    decided_at    BIGINT NOT NULL DEFAULT 0,
    UNIQUE (org_id, name)
);

-- +goose Down
DROP TABLE tools;
