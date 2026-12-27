-- +goose Up
-- Skills in the Agent Skills format (WI-67). A version is immutable: only its
-- approval state changes. files is the whole skill folder as JSON, scripts
-- included; nothing in it is ever run.
CREATE TABLE skills (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES orgs (id),
    name       TEXT NOT NULL,
    owner_id   TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    UNIQUE (org_id, name)
);

CREATE TABLE skill_versions (
    skill_id      TEXT NOT NULL REFERENCES skills (id) ON DELETE CASCADE,
    number        INTEGER NOT NULL,
    author_id     TEXT NOT NULL,
    description   TEXT NOT NULL,
    allowed_tools TEXT NOT NULL DEFAULT '',
    files         TEXT NOT NULL,
    status        TEXT NOT NULL,
    note          TEXT NOT NULL DEFAULT '',
    decided_by    TEXT NOT NULL DEFAULT '',
    created_at    BIGINT NOT NULL,
    decided_at    BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (skill_id, number)
);

-- +goose Down
DROP TABLE skill_versions;
DROP TABLE skills;
