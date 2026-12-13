CREATE INDEX IF NOT EXISTS ix_gateway_usage_events_experiment ON gateway_usage_events (experiment, created_at) WHERE experiment IS NOT NULL;
