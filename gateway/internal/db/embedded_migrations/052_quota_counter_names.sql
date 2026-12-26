BEGIN;

ALTER TABLE gateway_quota_counters ALTER COLUMN metric TYPE text;
ALTER TABLE gateway_quota_counters ALTER COLUMN window_key TYPE text;

COMMIT;
