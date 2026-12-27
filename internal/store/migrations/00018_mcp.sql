-- +goose Up
-- Remote MCP servers the gateway fronts (WI-63). secret holds the server's
-- credential sealed with the master key, bound to the row and its url.
CREATE TABLE mcp_servers (
    id          TEXT PRIMARY KEY,
    org_id      TEXT NOT NULL REFERENCES orgs (id),
    slug        TEXT NOT NULL,
    name        TEXT NOT NULL,
    url         TEXT NOT NULL,
    auth_header TEXT NOT NULL DEFAULT '',
    secret      TEXT NOT NULL DEFAULT '',
    enabled     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at  BIGINT NOT NULL,
    updated_at  BIGINT NOT NULL,
    UNIQUE (org_id, slug)
);

-- A key may use exactly the servers listed here; none by default.
CREATE TABLE mcp_grants (
    key_id    TEXT NOT NULL REFERENCES virtual_keys (id) ON DELETE CASCADE,
    server_id TEXT NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
    PRIMARY KEY (key_id, server_id)
);

CREATE INDEX idx_mcp_grants_server ON mcp_grants (server_id);

-- +goose Down
DROP TABLE mcp_grants;
DROP TABLE mcp_servers;
