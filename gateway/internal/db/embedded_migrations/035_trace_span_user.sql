BEGIN;

ALTER TABLE gateway_trace_spans ADD COLUMN IF NOT EXISTS user_id text;
CREATE INDEX IF NOT EXISTS ix_gateway_trace_spans_user_roots ON gateway_trace_spans (user_id, start_ns DESC) WHERE parent_span_id IS NULL;

COMMIT;
