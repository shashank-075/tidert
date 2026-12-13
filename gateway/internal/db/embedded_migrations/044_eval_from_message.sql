BEGIN;

ALTER TABLE gateway_eval_runs ADD COLUMN IF NOT EXISTS from_message integer NOT NULL DEFAULT 1;
ALTER TABLE gateway_eval_results ADD COLUMN IF NOT EXISTS message_durations text NOT NULL DEFAULT '[]';

COMMIT;
