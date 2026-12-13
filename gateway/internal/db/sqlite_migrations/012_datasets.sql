CREATE TABLE IF NOT EXISTS gateway_datasets (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "name" TEXT NOT NULL UNIQUE,
    "description" TEXT NOT NULL DEFAULT '',
    "created_ns" INTEGER NOT NULL,
    "updated_ns" INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS gateway_dataset_cases (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "dataset_id" INTEGER NOT NULL REFERENCES gateway_datasets ("id") ON DELETE CASCADE,
    "session_id" TEXT NOT NULL,
    "trace_id" TEXT NOT NULL DEFAULT '',
    "app_id" TEXT NOT NULL DEFAULT '',
    "user_id" TEXT NOT NULL DEFAULT '',
    "title" TEXT NOT NULL DEFAULT '',
    "reason" TEXT NOT NULL DEFAULT '',
    "note" TEXT NOT NULL DEFAULT '',
    "turns" INTEGER NOT NULL DEFAULT 0,
    "tool_calls" INTEGER NOT NULL DEFAULT 0,
    "complete" INTEGER NOT NULL DEFAULT 0,
    "gaps" TEXT NOT NULL DEFAULT '[]',
    "source_cost_usd" REAL NOT NULL DEFAULT 0,
    "view" BLOB,
    "events" BLOB,
    "events_bytes" INTEGER NOT NULL DEFAULT 0,
    "created_ns" INTEGER NOT NULL,
    "frozen_ns" INTEGER,
    UNIQUE ("dataset_id", "session_id", "trace_id")
);
CREATE INDEX IF NOT EXISTS ix_gateway_dataset_cases_dataset ON gateway_dataset_cases ("dataset_id", "id");
