CREATE TABLE IF NOT EXISTS gateway_alert_channels (
    id bigserial PRIMARY KEY,
    name text NOT NULL,
    kind text NOT NULL,
    target text NOT NULL DEFAULT '',
    secret bytea NOT NULL,
    hint text NOT NULL DEFAULT '',
    created_ns bigint NOT NULL
);

CREATE TABLE IF NOT EXISTS gateway_alert_rules (
    id bigserial PRIMARY KEY,
    name text NOT NULL,
    kind text NOT NULL,
    threshold double precision NOT NULL,
    window_minutes integer NOT NULL,
    app_id text NOT NULL DEFAULT '',
    channel_id bigint NOT NULL,
    repeat_minutes integer NOT NULL DEFAULT 0,
    enabled boolean NOT NULL DEFAULT true,
    state text NOT NULL DEFAULT 'ok',
    value double precision NOT NULL DEFAULT 0,
    checked_ns bigint NOT NULL DEFAULT 0,
    fired_ns bigint NOT NULL DEFAULT 0,
    notified_ns bigint NOT NULL DEFAULT 0,
    seen text NOT NULL DEFAULT '[]',
    created_ns bigint NOT NULL
);

CREATE TABLE IF NOT EXISTS gateway_alert_events (
    id bigserial PRIMARY KEY,
    rule_id bigint NOT NULL,
    channel_id bigint NOT NULL,
    at_ns bigint NOT NULL,
    kind text NOT NULL,
    value double precision NOT NULL DEFAULT 0,
    message text NOT NULL,
    delivered boolean NOT NULL,
    error text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ix_gateway_alert_events_rule ON gateway_alert_events (rule_id, id DESC);
