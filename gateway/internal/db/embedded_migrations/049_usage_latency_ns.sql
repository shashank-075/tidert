BEGIN;

ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS latency_ns bigint;
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS first_token_ns bigint;

COMMIT;
