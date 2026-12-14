BEGIN;

-- What a team decided about a failure cause of the traces' Failures view: resolved (with a note) or archived. A cause
-- with no row is open. A resolved cause that fails again after changed_ns reads as regressed.
CREATE TABLE IF NOT EXISTS gateway_failure_states (
    cause_key text PRIMARY KEY,
    kind text NOT NULL,
    step text NOT NULL,
    code text NOT NULL DEFAULT '',
    message text NOT NULL DEFAULT '',
    status text NOT NULL,
    note text NOT NULL DEFAULT '',
    changed_by text NOT NULL,
    changed_ns bigint NOT NULL
);

COMMIT;
