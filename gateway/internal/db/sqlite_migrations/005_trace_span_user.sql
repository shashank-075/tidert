ALTER TABLE gateway_trace_spans ADD COLUMN "user_id" TEXT;
CREATE INDEX IF NOT EXISTS ix_gateway_trace_spans_user_roots ON gateway_trace_spans (user_id, start_ns DESC) WHERE parent_span_id IS NULL;
