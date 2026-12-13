CREATE TABLE IF NOT EXISTS gateway_trace_content (
    "span_id" TEXT PRIMARY KEY,
    "trace_id" TEXT,
    "start_ns" INTEGER NOT NULL,
    "input" TEXT,
    "output" TEXT,
    "input_bytes" INTEGER NOT NULL DEFAULT 0,
    "output_bytes" INTEGER NOT NULL DEFAULT 0,
    "truncated" INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS ix_gateway_trace_content_start ON gateway_trace_content (start_ns);
