-- +goose Up
-- Outside checks of named guardrails (WI-79). check_config is the check's JSON
-- and is empty for a guardrail with rules. secret is the sealed JSON map of its
-- secret settings.
ALTER TABLE guardrails ADD COLUMN check_config TEXT NOT NULL DEFAULT '';
ALTER TABLE guardrails ADD COLUMN secret TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE guardrails DROP COLUMN secret;
ALTER TABLE guardrails DROP COLUMN check_config;
