BEGIN;

-- Who counted a call's tokens: 'provider' when the provider reported its usage, 'estimate' when it sent none and the
-- gateway estimated them from the prompt it sent and the text it received. An estimate is a last resort, always shown
-- as one, never as the provider's count.
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS usage_source text NOT NULL DEFAULT 'provider';

COMMIT;
