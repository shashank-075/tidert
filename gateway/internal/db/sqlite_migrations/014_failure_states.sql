CREATE TABLE IF NOT EXISTS gateway_failure_states (
    "cause_key" TEXT PRIMARY KEY,
    "kind" TEXT NOT NULL,
    "step" TEXT NOT NULL,
    "code" TEXT NOT NULL DEFAULT '',
    "message" TEXT NOT NULL DEFAULT '',
    "status" TEXT NOT NULL,
    "note" TEXT NOT NULL DEFAULT '',
    "changed_by" TEXT NOT NULL,
    "changed_ns" INTEGER NOT NULL
);
