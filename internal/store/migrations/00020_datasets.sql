-- +goose Up
-- Benchmark datasets (WI-76). A version is immutable and holds the whole set of
-- rows. sealed_rows is ciphertext only: rows are prompt text.
CREATE TABLE datasets (
    id         TEXT   PRIMARY KEY,
    org_id     TEXT   NOT NULL REFERENCES orgs (id),
    team_id    TEXT   NOT NULL REFERENCES teams (id),
    name       TEXT   NOT NULL,
    created_by TEXT   NOT NULL,
    created_at BIGINT NOT NULL,
    UNIQUE (team_id, name)
);
CREATE INDEX datasets_org ON datasets (org_id);

CREATE TABLE dataset_versions (
    dataset_id  TEXT   NOT NULL REFERENCES datasets (id) ON DELETE CASCADE,
    number      BIGINT NOT NULL,
    author_id   TEXT   NOT NULL,
    row_count   BIGINT NOT NULL,
    byte_count  BIGINT NOT NULL,
    sealed_rows TEXT   NOT NULL,
    created_at  BIGINT NOT NULL,
    PRIMARY KEY (dataset_id, number)
);

-- +goose Down
DROP TABLE dataset_versions;
DROP TABLE datasets;
