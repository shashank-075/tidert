BEGIN;

CREATE TABLE IF NOT EXISTS gateway_trace_content (
    span_id text PRIMARY KEY,
    trace_id text,
    start_ns bigint NOT NULL,
    input text,
    output text,
    input_bytes integer NOT NULL DEFAULT 0,
    output_bytes integer NOT NULL DEFAULT 0,
    truncated boolean NOT NULL DEFAULT false
);

CREATE INDEX IF NOT EXISTS ix_gateway_trace_content_start ON gateway_trace_content (start_ns);

COMMIT;
