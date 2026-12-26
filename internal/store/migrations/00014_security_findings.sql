-- +goose Up
-- What the security checks found (WI-48). dedup_key names the problem, so a
-- repeated scan updates one row. detail holds evidence: names, ids and counts,
-- never a secret or a body. There are no foreign keys: the subject is
-- polymorphic.
CREATE TABLE security_findings (
    id           TEXT PRIMARY KEY,
    org_id       TEXT NOT NULL,
    dedup_key    TEXT NOT NULL,
    kind         TEXT NOT NULL,
    severity     TEXT NOT NULL,
    subject_type TEXT NOT NULL,
    subject_id   TEXT NOT NULL,
    title        TEXT NOT NULL,
    detail       TEXT NOT NULL DEFAULT '{}',
    status       TEXT NOT NULL,
    first_seen   BIGINT NOT NULL,
    last_seen    BIGINT NOT NULL,
    UNIQUE (org_id, dedup_key)
);

-- +goose Down
DROP TABLE security_findings;
