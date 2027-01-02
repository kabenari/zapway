-- +goose Up
-- A promised or prepaid amount with one provider (WI-86), and why a request was
-- routed where it was. Times are Unix ms.
CREATE TABLE provider_commitments (
    provider_id          TEXT    PRIMARY KEY REFERENCES providers (id) ON DELETE CASCADE,
    kind                 TEXT    NOT NULL,
    amount_nanousd       BIGINT  NOT NULL,
    used_before_nanousd  BIGINT  NOT NULL DEFAULT 0,
    starts_at            BIGINT  NOT NULL,
    ends_at              BIGINT  NOT NULL,
    created_at           BIGINT  NOT NULL,
    updated_at           BIGINT  NOT NULL
);

ALTER TABLE recent_requests ADD COLUMN route_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE recent_requests DROP COLUMN route_reason;
DROP TABLE provider_commitments;
