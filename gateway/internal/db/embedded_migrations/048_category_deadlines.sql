BEGIN;

ALTER TABLE gateway_credential_categories ADD COLUMN IF NOT EXISTS first_token_timeout_ms int NOT NULL DEFAULT 30000;
ALTER TABLE gateway_credential_categories ADD COLUMN IF NOT EXISTS response_timeout_ms int NOT NULL DEFAULT 300000;
ALTER TABLE gateway_credential_categories ADD COLUMN IF NOT EXISTS race_after_ms int NOT NULL DEFAULT 0;
ALTER TABLE gateway_credential_categories ADD COLUMN IF NOT EXISTS max_inflight int NOT NULL DEFAULT 0;

COMMIT;
