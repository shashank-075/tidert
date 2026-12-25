BEGIN;

CREATE TABLE IF NOT EXISTS gateway_open_sessions (
    user_id text NOT NULL,
    session_id text NOT NULL,
    instance_id text NOT NULL,
    open_until_ns bigint NOT NULL,
    PRIMARY KEY (user_id, session_id, instance_id)
);

CREATE INDEX IF NOT EXISTS ix_gateway_open_sessions_until ON gateway_open_sessions (open_until_ns);

COMMIT;
