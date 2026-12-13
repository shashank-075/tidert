BEGIN;

CREATE TABLE IF NOT EXISTS gateway_experiment_sessions (
    experiment text NOT NULL,
    session_id text NOT NULL,
    variant text NOT NULL,
    source_session_id text,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (experiment, session_id)
);

COMMIT;
