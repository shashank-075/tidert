/**
 * TypeScript shapes returned by the gateway's admin endpoints.
 *
 * These mirror the Pydantic models in
 * the gateway's quota schema (internal/quota/schema.go) and the
 * route serializers in `quota_routes.py` / `usage_routes.py`. Update
 * both ends together.
 */

export type ResetStrategy =
  | "fixed"
  | "fixed_daily"
  | "fixed_weekly"
  | "fixed_monthly"
  | "rolling_from_first";

export interface QuotaRule {
  limit: number;
  reset: ResetStrategy;
}

export interface MetricQuota {
  per_minute?: QuotaRule;
  per_hour?: QuotaRule;
  per_day?: QuotaRule;
  per_week?: QuotaRule;
  per_month?: QuotaRule;
  custom?: Record<string, QuotaRule>;
}

export interface ModelOverride {
  requests?: MetricQuota;
  tokens_input?: MetricQuota;
  tokens_output?: MetricQuota;
  tokens_total?: MetricQuota;
  cost_usd?: MetricQuota;
  messages?: MetricQuota;
  /** Audio transcription duration (seconds). Set per-model to cap STT
   *  workloads independently of chat tokens. */
  audio_seconds?: MetricQuota;
  /** Count of transcription calls. */
  transcriptions?: MetricQuota;
}

export interface QuotaDefinition {
  requests?: MetricQuota;
  tokens_input?: MetricQuota;
  tokens_output?: MetricQuota;
  tokens_total?: MetricQuota;
  cost_usd?: MetricQuota;
  messages?: MetricQuota;
  audio_seconds?: MetricQuota;
  transcriptions?: MetricQuota;
  concurrent_sessions?: number;
  session_idle_seconds?: number;
  messages_per_session?: number;
  session_duration_seconds?: number;
  models?: Record<string, ModelOverride>;
}

export interface Plan {
  id: string;
  name: string;
  description: string | null;
  is_default: boolean;
  quota_def: QuotaDefinition;
  /** Credential-category whitelist. null = legacy (every credential
   *  reachable). Empty array = locked plan (no credentials). Non-empty
   *  = filter routes to credentials in the listed categories only. */
  allowed_categories: string[] | null;
  created_at: string | null;
  updated_at: string | null;
}

export interface PlanCreateInput {
  id: string;
  name: string;
  description?: string | null;
  is_default?: boolean;
  quota_def: QuotaDefinition;
  allowed_categories?: string[] | null;
}

export interface PlanUpdateInput {
  name?: string;
  description?: string | null;
  is_default?: boolean;
  quota_def?: QuotaDefinition;
  allowed_categories?: string[] | null;
}

// ── Per-user usage (block + counters snapshot) ─────────────────────

export interface BlockInfo {
  until: string;
  reason: string;
  metric: string;
  window: string;
  limit: number;
  actual: number;
}

export interface CounterRow {
  metric: string;
  window: string;
  value: number;
  bucket_start: string;
  bucket_end: string;
}

export interface UsageSnapshot {
  user_id: string;
  blocked: boolean;
  block_info: BlockInfo | null;
  counters: CounterRow[];
}

export interface UserQuotaView {
  user_id: string;
  plan_id: string | null;
  has_override: boolean;
  override_quota_def: QuotaDefinition | null;
  /** Per-user overage allowance (granted on top of plan + override).
   * NULL when none. Same JSON shape as a QuotaDefinition.
   * LEGACY ceiling bump — superseded by the USD wallet below. */
  extra_usage_def: QuotaDefinition | null;
  effective_limits: QuotaDefinition | null;
  /** USD overage WALLET: cash consumed AFTER the plan limit, drained by real
   * request cost, persisting across cycles. `balance` = remaining now,
   * `granted_total` = lifetime added. */
  overage_balance_usd: number;
  overage_granted_total_usd: number;
  usage: UsageSnapshot;
}

export interface UserPlanAssignInput {
  plan_id: string;
  override_quota_def?: QuotaDefinition;
}

// ── /v1/quota/me (the connected user's own view) ───────────────────

export interface MyQuota {
  user_id: string;
  limits: QuotaDefinition | null;
  usage: UsageSnapshot;
}

// ── /admin/usage/* aggregations ────────────────────────────────────

export interface UsageSummary {
  window: { from: string; to: string; label: string };
  active_users: number;
  totals: {
    requests: number;
    tokens_total: number;
    /** Tokens the models read, and wrote. */
    tokens_input?: number;
    tokens_output?: number;
    /** Requests whose provider reported no usage, for a model with no public tokenizer: billed, never measured. */
    estimated_requests?: number;
    cost_usd: number;
    /** What the users were billed this month, margin included. */
    billed_usd?: number;
    /** What the providers charged this month. */
    upstream_cost_usd?: number;
    /** billed_usd - upstream_cost_usd. */
    margin_usd?: number;
    /** Share of input tokens read from the provider's cache, 0 to 1. */
    cache_hit_rate?: number;
    cache_read_tokens?: number;
    cache_write_tokens?: number;
  };
}

export type UsageMetric =
  | "requests"
  | "messages"
  | "tokens_input"
  | "tokens_output"
  | "tokens_total"
  | "cost_usd"
  | "audio_seconds"
  | "audio_minutes"
  | "transcriptions";

export interface UsageTimelinePoint {
  date: string;
  value: number;
}

export interface UsageTimeline {
  metric: UsageMetric;
  days: number;
  series: UsageTimelinePoint[];
}

export interface UsageTopUser {
  user_id: string;
  value: number;
}

export interface UsageTopUsers {
  metric: UsageMetric;
  days: number;
  users: UsageTopUser[];
}

// ── per-provider / per-model breakdown (event-grain analytics) ─────

export interface UsageBreakdownRow {
  requests: number;
  tokens_total: number;
  tokens_input: number;
  tokens_output: number;
  cost_usd: number;
  users: number;
}

export interface UsageProviderRow extends UsageBreakdownRow {
  provider: string;
}

export interface UsageModelRow extends UsageBreakdownRow {
  model: string;
  provider: string;
}

export interface UsageTopProviders {
  days: number;
  providers: UsageProviderRow[];
}

export interface UsageTopModels {
  days: number;
  models: UsageModelRow[];
}

// ── monthly aggregation ────────────────────────────────────────────

export interface UsageMonthRow {
  month: string;            // YYYY-MM-01 (UTC, first of month)
  requests: number;
  tokens_total: number;
  cost_usd: number;
  active_users: number;
}

export interface UsageByMonth {
  months: number;
  series: UsageMonthRow[];
}

// ── latency / errors / stacked / heatmap ───────────────────────────

export interface LatencyStatsRow {
  provider: string;
  samples: number;
  p50_ms: number;
  p95_ms: number;
  p99_ms: number;
  max_ms: number;
}

export interface UsageLatencyStats {
  days: number;
  providers: LatencyStatsRow[];
}

export interface ErrorBreakdownRow {
  provider: string;
  error_class: string;
  count: number;
}

export interface UsageErrorBreakdown {
  days: number;
  total_requests: number;
  errors: ErrorBreakdownRow[];
}

export interface TimelineStackedRow {
  date: string;
  dimension: string;
  value: number;
}

export interface UsageTimelineStacked {
  dimension: "provider" | "model";
  metric: "requests" | "tokens_total" | "cost_usd";
  days: number;
  top_dimensions: string[];
  series: TimelineStackedRow[];
}

export interface HourlyHeatmapCell {
  dow: number;        // ISO day-of-week: 1 = Mon, 7 = Sun
  hour: number;       // 0..23 UTC
  requests: number;
  tokens: number;
}

export interface UsageHourlyHeatmap {
  days: number;
  cells: HourlyHeatmapCell[];
}
