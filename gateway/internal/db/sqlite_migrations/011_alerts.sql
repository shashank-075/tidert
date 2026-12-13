CREATE TABLE IF NOT EXISTS gateway_alert_channels (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "name" TEXT NOT NULL,
    "kind" TEXT NOT NULL,
    "target" TEXT NOT NULL DEFAULT '',
    "secret" BLOB NOT NULL,
    "hint" TEXT NOT NULL DEFAULT '',
    "created_ns" INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS gateway_alert_rules (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "name" TEXT NOT NULL,
    "kind" TEXT NOT NULL,
    "threshold" REAL NOT NULL,
    "window_minutes" INTEGER NOT NULL,
    "app_id" TEXT NOT NULL DEFAULT '',
    "channel_id" INTEGER NOT NULL,
    "repeat_minutes" INTEGER NOT NULL DEFAULT 0,
    "enabled" INTEGER NOT NULL DEFAULT 1,
    "state" TEXT NOT NULL DEFAULT 'ok',
    "value" REAL NOT NULL DEFAULT 0,
    "checked_ns" INTEGER NOT NULL DEFAULT 0,
    "fired_ns" INTEGER NOT NULL DEFAULT 0,
    "notified_ns" INTEGER NOT NULL DEFAULT 0,
    "seen" TEXT NOT NULL DEFAULT '[]',
    "created_ns" INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS gateway_alert_events (
    "id" INTEGER PRIMARY KEY AUTOINCREMENT,
    "rule_id" INTEGER NOT NULL,
    "channel_id" INTEGER NOT NULL,
    "at_ns" INTEGER NOT NULL,
    "kind" TEXT NOT NULL,
    "value" REAL NOT NULL DEFAULT 0,
    "message" TEXT NOT NULL,
    "delivered" INTEGER NOT NULL,
    "error" TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ix_gateway_alert_events_rule ON gateway_alert_events (rule_id, id);
