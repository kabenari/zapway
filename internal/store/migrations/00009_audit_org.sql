-- +goose Up
ALTER TABLE audit_events ADD COLUMN org_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE audit_events DROP COLUMN org_id;
