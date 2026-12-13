BEGIN;

ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS client_version text;
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS experiment text;
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS variant text;
CREATE INDEX IF NOT EXISTS ix_gateway_usage_events_experiment ON gateway_usage_events (experiment, created_at) WHERE experiment IS NOT NULL;

COMMIT;
