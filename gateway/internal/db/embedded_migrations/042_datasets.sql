BEGIN;

CREATE TABLE IF NOT EXISTS gateway_datasets (
    id bigserial PRIMARY KEY,
    name text NOT NULL UNIQUE,
    description text NOT NULL DEFAULT '',
    created_ns bigint NOT NULL,
    updated_ns bigint NOT NULL
);

CREATE TABLE IF NOT EXISTS gateway_dataset_cases (
    id bigserial PRIMARY KEY,
    dataset_id bigint NOT NULL REFERENCES gateway_datasets (id) ON DELETE CASCADE,
    session_id text NOT NULL,
    trace_id text NOT NULL DEFAULT '',
    app_id text NOT NULL DEFAULT '',
    user_id text NOT NULL DEFAULT '',
    title text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    note text NOT NULL DEFAULT '',
    turns integer NOT NULL DEFAULT 0,
    tool_calls integer NOT NULL DEFAULT 0,
    complete boolean NOT NULL DEFAULT false,
    gaps text NOT NULL DEFAULT '[]',
    source_cost_usd double precision NOT NULL DEFAULT 0,
    view bytea,
    events bytea,
    events_bytes integer NOT NULL DEFAULT 0,
    created_ns bigint NOT NULL,
    frozen_ns bigint,
    UNIQUE (dataset_id, session_id, trace_id)
);

CREATE INDEX IF NOT EXISTS ix_gateway_dataset_cases_dataset ON gateway_dataset_cases (dataset_id, id DESC);

COMMIT;
