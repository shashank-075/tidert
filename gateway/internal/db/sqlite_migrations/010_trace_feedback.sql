CREATE TABLE IF NOT EXISTS gateway_trace_feedback (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "trace_id" TEXT NOT NULL,
    "span_id" TEXT NOT NULL DEFAULT '',
    "kind" TEXT NOT NULL,
    "score" INTEGER,
    "label" TEXT NOT NULL DEFAULT '',
    "comment" TEXT NOT NULL DEFAULT '',
    "author" TEXT NOT NULL,
    "owner_id" TEXT NOT NULL DEFAULT '',
    "user_id" TEXT NOT NULL DEFAULT '',
    "session_id" TEXT NOT NULL DEFAULT '',
    "app_id" TEXT NOT NULL DEFAULT '',
    "created_ns" INTEGER NOT NULL,
    "reviewed_ns" INTEGER,
    "reviewed_by" TEXT
);
CREATE INDEX IF NOT EXISTS ix_gateway_trace_feedback_trace ON gateway_trace_feedback (trace_id);
CREATE INDEX IF NOT EXISTS ix_gateway_trace_feedback_created ON gateway_trace_feedback (created_ns);
