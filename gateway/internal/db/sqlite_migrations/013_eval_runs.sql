CREATE TABLE IF NOT EXISTS gateway_eval_runs (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "dataset_id" INTEGER NOT NULL REFERENCES gateway_datasets ("id") ON DELETE CASCADE,
    "name" TEXT NOT NULL DEFAULT '',
    "mode" TEXT NOT NULL,
    "model" TEXT NOT NULL DEFAULT '',
    "messages" INTEGER NOT NULL DEFAULT 0,
    "budget_usd" REAL NOT NULL,
    "estimate_usd" REAL NOT NULL DEFAULT 0,
    "status" TEXT NOT NULL,
    "stop_requested" INTEGER NOT NULL DEFAULT 0,
    "error" TEXT NOT NULL DEFAULT '',
    "runner" TEXT NOT NULL DEFAULT '',
    "created_by" TEXT NOT NULL DEFAULT '',
    "created_ns" INTEGER NOT NULL,
    "started_ns" INTEGER,
    "finished_ns" INTEGER
);
CREATE INDEX IF NOT EXISTS ix_gateway_eval_runs_status ON gateway_eval_runs ("status", "id");
CREATE TABLE IF NOT EXISTS gateway_eval_results (
    "run_id" INTEGER NOT NULL REFERENCES gateway_eval_runs ("id") ON DELETE CASCADE,
    "case_id" INTEGER NOT NULL,
    "position" INTEGER NOT NULL,
    "title" TEXT NOT NULL DEFAULT '',
    "source_session_id" TEXT NOT NULL,
    "estimate_usd" REAL NOT NULL DEFAULT 0,
    "status" TEXT NOT NULL,
    "replay_session_id" TEXT NOT NULL DEFAULT '',
    "message_starts" TEXT NOT NULL DEFAULT '[]',
    "verdicts" TEXT NOT NULL DEFAULT '{}',
    "matches" TEXT NOT NULL DEFAULT '{}',
    "error" TEXT NOT NULL DEFAULT '',
    "started_ns" INTEGER,
    "finished_ns" INTEGER,
    PRIMARY KEY ("run_id", "case_id")
);
