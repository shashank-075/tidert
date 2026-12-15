CREATE TABLE IF NOT EXISTS gateway_failure_events (
    "cause_key" TEXT NOT NULL,
    "status" TEXT NOT NULL,
    "note" TEXT NOT NULL DEFAULT '',
    "fix_ref" TEXT NOT NULL DEFAULT '',
    "changed_by" TEXT NOT NULL,
    "changed_ns" INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_gateway_failure_events_cause ON gateway_failure_events (cause_key, changed_ns);
