BEGIN;

ALTER TABLE gateway_trace_spans ADD COLUMN IF NOT EXISTS events jsonb;

COMMIT;
