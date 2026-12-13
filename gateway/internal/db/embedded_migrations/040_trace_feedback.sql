BEGIN;

CREATE TABLE IF NOT EXISTS gateway_trace_feedback (
    id bigserial PRIMARY KEY,
    trace_id text NOT NULL,
    span_id text NOT NULL DEFAULT '',
    kind text NOT NULL,
    score smallint,
    label text NOT NULL DEFAULT '',
    comment text NOT NULL DEFAULT '',
    author text NOT NULL,
    owner_id text NOT NULL DEFAULT '',
    user_id text NOT NULL DEFAULT '',
    session_id text NOT NULL DEFAULT '',
    app_id text NOT NULL DEFAULT '',
    created_ns bigint NOT NULL,
    reviewed_ns bigint,
    reviewed_by text
);

CREATE INDEX IF NOT EXISTS ix_gateway_trace_feedback_trace ON gateway_trace_feedback (trace_id);
CREATE INDEX IF NOT EXISTS ix_gateway_trace_feedback_created ON gateway_trace_feedback (created_ns DESC);

COMMIT;
