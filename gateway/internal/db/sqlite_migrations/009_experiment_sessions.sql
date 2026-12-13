CREATE TABLE IF NOT EXISTS gateway_experiment_sessions (
    experiment TEXT NOT NULL,
    session_id TEXT NOT NULL,
    variant TEXT NOT NULL,
    source_session_id TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (experiment, session_id)
);
