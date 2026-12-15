BEGIN;

-- The fix a team links when it resolves a failure cause (a pull request, a commit), and every decision taken on a
-- cause, oldest first: resolved, regressed and resolved again stay readable.
ALTER TABLE gateway_failure_states ADD COLUMN IF NOT EXISTS fix_ref text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS gateway_failure_events (
    cause_key text NOT NULL,
    status text NOT NULL,
    note text NOT NULL DEFAULT '',
    fix_ref text NOT NULL DEFAULT '',
    changed_by text NOT NULL,
    changed_ns bigint NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_gateway_failure_events_cause ON gateway_failure_events (cause_key, changed_ns);

COMMIT;
