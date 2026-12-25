CREATE TABLE IF NOT EXISTS gateway_open_sessions (
    "user_id" TEXT NOT NULL,
    "session_id" TEXT NOT NULL,
    "instance_id" TEXT NOT NULL,
    "open_until_ns" INTEGER NOT NULL,
    PRIMARY KEY ("user_id", "session_id", "instance_id")
);

CREATE INDEX IF NOT EXISTS ix_gateway_open_sessions_until ON gateway_open_sessions (open_until_ns);
