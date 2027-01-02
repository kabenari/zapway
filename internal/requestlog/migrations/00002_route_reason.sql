-- +goose Up
-- Why a headroom config picked the target (WI-86).
ALTER TABLE request_logs ADD COLUMN route_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE request_logs DROP COLUMN route_reason;
