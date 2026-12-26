BEGIN;

ALTER TABLE gateway_credential_categories ADD COLUMN IF NOT EXISTS auth_block_s integer NOT NULL DEFAULT 300;
ALTER TABLE gateway_credential_categories ADD COLUMN IF NOT EXISTS out_of_credit_block_s integer NOT NULL DEFAULT 3600;

COMMIT;
