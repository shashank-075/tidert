BEGIN;

CREATE TABLE IF NOT EXISTS gateway_eval_runs (
    id bigserial PRIMARY KEY,
    dataset_id bigint NOT NULL REFERENCES gateway_datasets (id) ON DELETE CASCADE,
    name text NOT NULL DEFAULT '',
    mode text NOT NULL,
    model text NOT NULL DEFAULT '',
    messages integer NOT NULL DEFAULT 0,
    budget_usd double precision NOT NULL,
    estimate_usd double precision NOT NULL DEFAULT 0,
    status text NOT NULL,
    stop_requested boolean NOT NULL DEFAULT false,
    error text NOT NULL DEFAULT '',
    runner text NOT NULL DEFAULT '',
    created_by text NOT NULL DEFAULT '',
    created_ns bigint NOT NULL,
    started_ns bigint,
    finished_ns bigint
);

CREATE INDEX IF NOT EXISTS ix_gateway_eval_runs_status ON gateway_eval_runs (status, id);

CREATE TABLE IF NOT EXISTS gateway_eval_results (
    run_id bigint NOT NULL REFERENCES gateway_eval_runs (id) ON DELETE CASCADE,
    case_id bigint NOT NULL,
    position integer NOT NULL,
    title text NOT NULL DEFAULT '',
    source_session_id text NOT NULL,
    estimate_usd double precision NOT NULL DEFAULT 0,
    status text NOT NULL,
    replay_session_id text NOT NULL DEFAULT '',
    message_starts text NOT NULL DEFAULT '[]',
    verdicts text NOT NULL DEFAULT '{}',
    matches text NOT NULL DEFAULT '{}',
    error text NOT NULL DEFAULT '',
    started_ns bigint,
    finished_ns bigint,
    PRIMARY KEY (run_id, case_id)
);

COMMIT;
