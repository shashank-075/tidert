/**
 * TanStack Query hooks for /admin/usage/*.
 *
 * The Usage page mounts three independent queries (summary,
 * timeline, top-users); they refetch on a 60-second interval to
 * keep the charts fresh without making the dashboard chatty.
 */

import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api } from "./client";
import type {
  UsageByMonth,
  UsageErrorBreakdown,
  UsageHourlyHeatmap,
  UsageLatencyStats,
  UsageMetric,
  UsageSummary,
  UsageTimeline,
  UsageTimelineStacked,
  UsageTopModels,
  UsageTopProviders,
  UsageTopUsers,
} from "./types";
import { spanKey, spanQuery, type Span } from "@/lib/period";

/** The totals of a period; without one, of the month so far. */
export function useUsageSummary(span?: Span, enabled = true) {
  return useQuery({
    queryKey: ["usage", "summary", span ? spanKey(span) : "month"],
    enabled,
    queryFn: () => api<UsageSummary>(`/admin/usage/summary${span ? `?${spanQuery(span)}` : ""}`),
    refetchInterval: 60_000,
  });
}

export function useUsageTimeline(metric: UsageMetric, span: Span) {
  return useQuery({
    queryKey: ["usage", "timeline", metric, spanKey(span)],
    queryFn: () =>
      api<UsageTimeline>(
        `/admin/usage/timeline?metric=${encodeURIComponent(metric)}&${spanQuery(span)}`,
      ),
    refetchInterval: 60_000,
  });
}

export function useUsageTopUsers(metric: UsageMetric, span: Span, limit = 10) {
  return useQuery({
    queryKey: ["usage", "top-users", metric, spanKey(span), limit],
    queryFn: () =>
      api<UsageTopUsers>(
        `/admin/usage/top-users?metric=${encodeURIComponent(metric)}&${spanQuery(span)}&limit=${limit}`,
      ),
    refetchInterval: 60_000,
  });
}

export function useUsageTopProviders(span: Span, limit = 10) {
  return useQuery({
    queryKey: ["usage", "top-providers", spanKey(span), limit],
    queryFn: () =>
      api<UsageTopProviders>(
        `/admin/usage/top-providers?${spanQuery(span)}&limit=${limit}`,
      ),
    refetchInterval: 60_000,
  });
}

export function useUsageTopModels(span: Span, limit = 10) {
  return useQuery({
    queryKey: ["usage", "top-models", spanKey(span), limit],
    queryFn: () =>
      api<UsageTopModels>(
        `/admin/usage/top-models?${spanQuery(span)}&limit=${limit}`,
      ),
    refetchInterval: 60_000,
  });
}

export function useUsageByMonth(months: number = 6) {
  return useQuery({
    queryKey: ["usage", "by-month", months],
    queryFn: () =>
      api<UsageByMonth>(`/admin/usage/by-month?months=${months}`),
    refetchInterval: 60_000,
  });
}

export function useUsageLatencyStats(span: Span = 7) {
  return useQuery({
    queryKey: ["usage", "latency-stats", spanKey(span)],
    queryFn: () =>
      api<UsageLatencyStats>(`/admin/usage/latency-stats?${spanQuery(span)}`),
    refetchInterval: 60_000,
  });
}

export function useUsageErrorBreakdown(span: Span = 7) {
  return useQuery({
    queryKey: ["usage", "error-breakdown", spanKey(span)],
    queryFn: () =>
      api<UsageErrorBreakdown>(`/admin/usage/error-breakdown?${spanQuery(span)}`),
    refetchInterval: 60_000,
  });
}

export type StackedMetric =
  | "requests"
  | "messages"
  | "tokens_input"
  | "tokens_output"
  | "tokens_total"
  | "cost_usd"
  | "audio_seconds"
  | "audio_minutes"
  | "transcriptions";

export function useUsageTimelineStacked(
  dimension: "provider" | "model",
  metric: StackedMetric,
  span: Span,
  top: number = 6,
) {
  return useQuery({
    queryKey: ["usage", "timeline-stacked", dimension, metric, spanKey(span), top],
    queryFn: () =>
      api<UsageTimelineStacked>(
        `/admin/usage/timeline-stacked?dimension=${dimension}&metric=${encodeURIComponent(metric)}&${spanQuery(span)}&top=${top}`,
      ),
    refetchInterval: 60_000,
  });
}

export function useUsageHourlyHeatmap(span: Span = 30) {
  return useQuery({
    queryKey: ["usage", "hourly-heatmap", spanKey(span)],
    queryFn: () =>
      api<UsageHourlyHeatmap>(`/admin/usage/hourly-heatmap?${spanQuery(span)}`),
    refetchInterval: 60_000,
  });
}

// ── Observability stats (cache, failover, served-by, truncation) ──

export type UsageCacheStats = {
  days: number;
  total_requests: number;
  cache_hits: number;
  hit_rate: number;
  timeline: { day: string; total: number; hits: number; hit_rate: number }[];
};

export function useUsageCacheStats(span: Span = 7) {
  return useQuery({
    queryKey: ["usage", "cache-stats", spanKey(span)],
    queryFn: () => api<UsageCacheStats>(`/admin/usage/cache-stats?${spanQuery(span)}`),
    refetchInterval: 60_000,
  });
}

export type UsageFailoverStats = {
  days: number;
  total_requests: number;
  failover_requests: number;
  failover_rate: number;
  failing_providers: { provider: string; events: number }[];
  saved_by: { provider: string; events: number }[];
};

export function useUsageFailoverStats(span: Span = 7, limit: number = 10) {
  return useQuery({
    queryKey: ["usage", "failover-stats", spanKey(span), limit],
    queryFn: () =>
      api<UsageFailoverStats>(
        `/admin/usage/failover-stats?${spanQuery(span)}&limit=${limit}`,
      ),
    refetchInterval: 60_000,
  });
}

export type UsageServedBy = {
  days: number;
  served_by: {
    provider: string;
    requests: number;
    tokens_total: number;
    cost_usd: number;
    avg_latency_ms: number | null;
    via_failover: number;
  }[];
};

export function useUsageServedBy(span: Span = 7, limit: number = 20) {
  return useQuery({
    queryKey: ["usage", "served-by", spanKey(span), limit],
    queryFn: () =>
      api<UsageServedBy>(`/admin/usage/served-by?${spanQuery(span)}&limit=${limit}`),
    refetchInterval: 60_000,
  });
}

export type UsageTruncationStats = {
  days: number;
  total_requests: number;
  truncated_requests: number;
  truncation_rate: number;
  total_blocks_dropped: number;
  by_served_by: {
    provider: string;
    truncated_requests: number;
    total_dropped: number;
  }[];
};

export function useUsageTruncationStats(span: Span = 7) {
  return useQuery({
    queryKey: ["usage", "truncation-stats", spanKey(span)],
    queryFn: () =>
      api<UsageTruncationStats>(`/admin/usage/truncation-stats?${spanQuery(span)}`),
    refetchInterval: 60_000,
  });
}

// ── Per-attribution analytics (app / agent / session / run) ───────
//
// Granular breakdown by the 4 attribution IDs the daemon forwards on
// every dispatch. Powers the per-user dashboard view + debug drilldowns.
// All queries hit partial indexes (migration 0016); sub-100ms even on
// large partitions. None of these touch the gateway dispatch hot path.

export type UsageAppRow = {
  app_id: string;
  requests: number;
  tokens_total: number;
  tokens_input: number;
  tokens_output: number;
  cost_usd: number;
  users: number;
  agents: number;
  sessions: number;
  avg_latency_ms: number | null;
  first_seen_at: string | null;
  last_seen_at: string | null;
};

export type UsageByApp = {
  days: number;
  user_id: string | null;
  apps: UsageAppRow[];
};

/**
 * Top apps over the window. When ``userId`` is set, scopes to that
 * user (per-user-per-app breakdown); useful on the user detail page.
 */
export function useUsageByApp(
  span: Span = 30,
  limit: number = 50,
  userId?: string,
) {
  return useQuery({
    queryKey: ["usage", "by-app", spanKey(span), limit, userId ?? null],
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(span));
      qs.set("limit", String(limit));
      if (userId) qs.set("user_id", userId);
      return api<UsageByApp>(`/admin/usage/by-app?${qs.toString()}`);
    },
    refetchInterval: 60_000,
  });
}

export type UsageAppUserRow = {
  user_id: string;
  requests: number;
  tokens_total: number;
  cost_usd: number;
  sessions: number;
  last_seen_at: string | null;
};

export type UsageAppUsers = {
  days: number;
  app_id: string;
  users: UsageAppUserRow[];
};

/** Top users of one app. "Who is consuming my budget on app X". */
export function useUsageAppUsers(
  appId: string,
  span: Span = 30,
  limit: number = 50,
) {
  return useQuery({
    queryKey: ["usage", "by-app", appId, "users", spanKey(span), limit],
    queryFn: () =>
      api<UsageAppUsers>(
        `/admin/usage/by-app/${encodeURIComponent(appId)}/users?${spanQuery(span)}&limit=${limit}`,
      ),
    refetchInterval: 60_000,
    enabled: !!appId,
  });
}

export type UsageAppAgentRow = {
  agent_id: string;
  requests: number;
  tokens_total: number;
  cost_usd: number;
  users: number;
  sessions: number;
  avg_latency_ms: number | null;
  last_seen_at: string | null;
};

export type UsageAppAgents = {
  days: number;
  app_id: string;
  user_id: string | null;
  agents: UsageAppAgentRow[];
};

/** Top agents (incl. sub-agents) for one app. Optional user_id scope. */
export function useUsageAppAgents(
  appId: string,
  span: Span = 30,
  limit: number = 50,
  userId?: string,
) {
  return useQuery({
    queryKey: ["usage", "by-app", appId, "agents", spanKey(span), limit, userId ?? null],
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(span));
      qs.set("limit", String(limit));
      if (userId) qs.set("user_id", userId);
      return api<UsageAppAgents>(
        `/admin/usage/by-app/${encodeURIComponent(appId)}/agents?${qs.toString()}`,
      );
    },
    refetchInterval: 60_000,
    enabled: !!appId,
  });
}

export type UsageUserAppRow = {
  app_id: string;
  requests: number;
  tokens_total: number;
  cost_usd: number;
  sessions: number;
  agents: number;
  last_seen_at: string | null;
};

export type UsageUserApps = {
  days: number;
  user_id: string;
  apps: UsageUserAppRow[];
};

/**
 * Apps a single user has consumed. Powers the user dashboard:
 * "where did my budget go this month".
 */
export function useUsageUserApps(
  userId: string,
  span: Span = 30,
  limit: number = 50,
) {
  return useQuery({
    queryKey: ["usage", "by-user", userId, "apps", spanKey(span), limit],
    queryFn: () =>
      api<UsageUserApps>(
        `/admin/usage/by-user/${encodeURIComponent(userId)}/apps?${spanQuery(span)}&limit=${limit}`,
      ),
    refetchInterval: 60_000,
    enabled: !!userId,
  });
}

export type UsageEvent = {
  id: string;
  ts: string | null;
  user_id: string | null;
  app_id: string | null;
  agent_id: string | null;
  run_id?: string | null;
  session_id?: string | null;
  provider: string | null;
  model: string | null;
  served_by: string | null;
  kind: string | null;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  latency_ms: number | null;
  error_class: string | null;
  error_code?: string | null;
  upstream_status?: number | null;
  error_detail?: string | null;
  attempts: number;
  failover_trail: string[] | null;
  truncated_dropped: number;
  cache_hit: boolean;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  agent_role?: string | null;
  trace_id?: string | null;
  /** "provider" when the provider reported the tokens, "estimate" when it sent none and the gateway estimated them. */
  usage_source?: string;
};

export type SessionRoleCost = {
  role: string;
  background: boolean;
  calls: number;
  cost_usd: number;
  prompt_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  completion_tokens: number;
};

export type SessionTurn = {
  trace_id: string;
  start: string;
  end: string;
  calls: number;
  background_calls: number;
  cost_usd: number;
  background_cost_usd: number;
  peak_prompt_tokens: number;
};

export type SessionSignal = {
  kind:
    | "background_cost"
    | "background_cache_low"
    | "background_output_heavy"
    | "context_near_window"
    | "heaviest_turn"
    | "cache_working"
    | "cache_low"
    | string;
  severity: "high" | "medium" | "info" | "good" | string;
  values: Record<string, number | string>;
};

export type SessionAnalysis = {
  cost_usd: number;
  by_role: SessionRoleCost[];
  window_tokens: number;
  peak_prompt_tokens: number;
  turns: SessionTurn[];
  signals: SessionSignal[];
  runtime_events?: SessionRuntimeEvent[];
};

export type SessionRuntimeEvent = { name: string; at: string; trace_id: string; values: Record<string, number> };

export type UsageScopeSummary = {
  total_requests: number;
  total_tokens: number;
  total_cost_usd: number;
  first_ts?: string | null;
  last_ts?: string | null;
  distinct_agents?: number;
  distinct_runs?: number;
  cache_hits?: number;
  failovers?: number;
};

export type UsageSessionDetail = {
  session_id: string;
  events: UsageEvent[];
  summary: UsageScopeSummary;
  truncated?: boolean;
  analysis?: SessionAnalysis;
};

/** Full timeline of one session, with where its money went. The gateway returns up to 1000 calls by default. */
export function useUsageSession(sessionId: string) {
  return useQuery({
    queryKey: ["usage", "session", sessionId],
    queryFn: () =>
      api<UsageSessionDetail>(
        `/admin/usage/sessions/${encodeURIComponent(sessionId)}`,
      ),
    refetchInterval: 30_000,
    enabled: !!sessionId,
  });
}

export type UsageRunDetail = {
  run_id: string;
  events: UsageEvent[];
  summary: UsageScopeSummary;
};

/** Detail of one run (typically one agent_loop turn from the daemon). */
export function useUsageRun(runId: string) {
  return useQuery({
    queryKey: ["usage", "run", runId],
    queryFn: () =>
      api<UsageRunDetail>(`/admin/usage/runs/${encodeURIComponent(runId)}`),
    refetchInterval: 30_000,
    enabled: !!runId,
  });
}


// ── Live view (last 60s) ──────────────────────────────────────────


export type UsageLive = {
  window_seconds: number;
  now: string;
  last_event_at: string | null;
  rps: number;
  requests: number;
  tokens_total: number;
  cost_usd: number;
  active_users: number;
  active_sessions: number;
  errors: number;
  cache_hits: number;
  failover_requests: number;
  avg_latency_ms: number | null;
  p50_latency_ms: number | null;
  p95_latency_ms: number | null;
  p99_latency_ms: number | null;
  top_served_by: { provider: string; requests: number }[];
  top_users: { user_id: string; requests: number; cost_usd: number }[];
};

export type LiveSession = {
  session_id: string;
  user_id: string;
  app_id: string;
  model: string;
  calls: number;
  agents: number;
  tokens: number;
  cost_usd: number;
  errors: number;
  first_call_at: string;
  last_call_at: string;
};

export type LiveSessions = { window_seconds: number; now: string; total: number; sessions: LiveSession[] };

/** Conversations with a model call in the window, sub-agents folded in; refreshes every 3s. */
export function useLiveSessions(windowSeconds = 300, limit = 20) {
  return useQuery({
    queryKey: ["usage", "live", "sessions", windowSeconds, limit],
    queryFn: () => api<LiveSessions>(`/admin/usage/live/sessions?window_seconds=${windowSeconds}&limit=${limit}`),
    refetchInterval: 3_000,
  });
}

/** Real-time activity, refreshes every 5s. */
export function useUsageLive(windowSeconds: number = 60) {
  return useQuery({
    queryKey: ["usage", "live", windowSeconds],
    queryFn: () =>
      api<UsageLive>(`/admin/usage/live?window_seconds=${windowSeconds}`),
    refetchInterval: 5_000,
  });
}


// ── Cost forecasting ───────────────────────────────────────────────


export type UsageForecast = {
  user_id: string;
  days_lookback: number;
  daily_avg_cost_usd: number;
  daily_avg_tokens: number;
  daily_avg_requests: number;
  month_to_date_cost_usd: number;
  days_remaining_in_month: number;
  projected_eom_cost_usd: number;
  series: { day: string; requests: number; tokens: number; cost_usd: number }[];
};

export function useUsageForecast(userId: string, daysLookback: number = 7) {
  return useQuery({
    queryKey: ["usage", "forecast", userId, daysLookback],
    queryFn: () =>
      api<UsageForecast>(
        `/admin/usage/forecast/${encodeURIComponent(userId)}?days_lookback=${daysLookback}`,
      ),
    refetchInterval: 60_000,
    enabled: !!userId,
  });
}


// ── Conversation depth ────────────────────────────────────────────


export type UsageConversations = {
  days: number;
  app_id: string | null;
  user_id: string | null;
  total_sessions: number;
  single_event_sessions: number;
  avg_events_per_session: number;
  median_events_per_session: number;
  p95_events_per_session: number;
  max_events_per_session: number;
  by_app: {
    app_id: string;
    sessions: number;
    avg_events_per_session: number;
    p95_events_per_session: number;
    max_events_per_session: number;
  }[];
};

export function useUsageConversations(
  span: Span = 7,
  appId?: string,
  userId?: string,
  limit: number = 50,
) {
  return useQuery({
    queryKey: ["usage", "conversations", spanKey(span), appId ?? null, userId ?? null, limit],
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(span));
      qs.set("limit", String(limit));
      if (appId) qs.set("app_id", appId);
      if (userId) qs.set("user_id", userId);
      return api<UsageConversations>(`/admin/usage/conversations?${qs.toString()}`);
    },
    refetchInterval: 60_000,
  });
}


// ── Sessions list (recent activity index) ─────────────────────────


export type UsageSessionRow = {
  session_id: string;
  user_id: string | null;
  app_id: string | null;
  first_seen_at: string | null;
  last_seen_at: string | null;
  events: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_usd: number;
  distinct_agents: number;
  errors: number;
  cache_hits: number;
  failovers: number;
};

export type UsageSessionsList = {
  days: number;
  user_id: string | null;
  app_id: string | null;
  sessions: UsageSessionRow[];
};

export function useUsageSessionsList(
  span: Span = 7,
  limit: number = 50,
  userId?: string,
  appId?: string,
  sort?: { key: string; dir: "asc" | "desc" },
) {
  return useQuery({
    queryKey: ["usage", "sessions-list", spanKey(span), limit, userId ?? null, appId ?? null, sort?.key ?? null, sort?.dir ?? null],
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(span));
      qs.set("limit", String(limit));
      if (userId) qs.set("user_id", userId);
      if (appId) qs.set("app_id", appId);
      if (sort) {
        qs.set("sort", sort.key);
        qs.set("order", sort.dir);
      }
      return api<UsageSessionsList>(`/admin/usage/sessions?${qs.toString()}`);
    },
    refetchInterval: 30_000,
  });
}


// ── Anomalies (z-score on yesterday's burn rate) ──────────────────


export type UsageAnomaly = {
  user_id: string;
  kind: "spike" | "drop" | "idle";
  z_score: number | null;
  yesterday_cost_usd: number;
  yesterday_requests: number;
  baseline_mean_cost_usd: number;
  baseline_std_cost_usd: number;
  baseline_mean_requests: number;
  baseline_active_days: number;
};

export type UsageAnomalies = {
  days_baseline: number;
  z_threshold: number;
  yesterday_date: string;
  anomalies: UsageAnomaly[];
};

export function useUsageAnomalies(
  daysBaseline: number = 14,
  zThreshold: number = 2.0,
  limit: number = 50,
) {
  return useQuery({
    queryKey: ["usage", "anomalies", daysBaseline, zThreshold, limit],
    queryFn: () =>
      api<UsageAnomalies>(
        `/admin/usage/anomalies?days_baseline=${daysBaseline}&z_threshold=${zThreshold}&limit=${limit}`,
      ),
    refetchInterval: 5 * 60_000, // 5 min
  });
}


// ── /v1/usage/me/* (caller's own usage, no admin role required) ───





// One row of a request event - every event, not aggregated. session_id
// is null for a request made directly with an API key (no daemon
// session behind it) - that's expected, not missing data.
export type UsageRequestRow = {
  id: string;
  created_at: string;
  provider: string;
  model: string;
  agent_id: string | null;
  agent_role: string | null;
  app_id: string | null;
  session_id: string | null;
  prompt_tokens: number;
  completion_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  latency_ms: number;
  cost_usd: number;
  served_by: string;
  error_class: string;
  error_code?: string | null;
  upstream_status?: number | null;
  error_detail?: string | null;
  kind: string;
  attempts: number;
};

// A row/event carrying the failure fields. Both the request list and the
// session/run timeline satisfy this, so errorLabel works on either.
export type WithErrorInfo = {
  error_class?: string | null;
  error_code?: string | null;
  upstream_status?: number | null;
  error_detail?: string | null;
};

// errorLabel turns the recorded error fields into what to show on a badge.
// Prefers the fine-grained reason ("rate_limit 429") over the coarse class
// ("upstream_error"), and returns the raw upstream message as `detail` for a
// tooltip. Returns null when the row is not an error.
export function errorLabel(e: WithErrorInfo): { label: string; detail: string } | null {
  const code = (e.error_code ?? "").trim();
  const cls = (e.error_class ?? "").trim();
  if (!code && !cls) return null;
  let label = code || cls;
  if (e.upstream_status) label += " " + e.upstream_status;
  return { label, detail: (e.error_detail ?? "").trim() };
}



// Admin-wide row: same shape as UsageRequestRow plus which user made the
// request - the whole point of the admin console is seeing everyone,
// not one scoped account.
export type UsageRequestRowAdmin = UsageRequestRow & { user_id: string };

// Aggregate over the exact same filters + window as `items` below - the
// summary strip always describes precisely what the table is paging
// through, never a mismatched wider or narrower set.
export type UsageRequestsSummary = {
  requests: number;
  prompt_tokens: number;
  completion_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd: number;
  avg_latency_ms: number;
  errors: number;
  distinct_users: number;
  distinct_models: number;
};

export type UsageRequestsPageAdmin = {
  days: number;
  summary: UsageRequestsSummary;
  items: UsageRequestRowAdmin[];
  has_more: boolean;
  next_cursor?: string;
};

/**
 * Every request across every user - the admin console's raw event feed,
 * plus an aggregate summary over the same filtered window (requests,
 * tokens, cache, cost, avg latency, errors, distinct users/models).
 * Optional `userId`/`model`/`appId`/`sessionId` narrow the whole thing
 * (both the list and the summary) - e.g. drill-down from a by-app /
 * by-user view.
 *
 * Keyset-paginated on (created_at, id), backed by idx_gue_user_created:
 * stays index-backed at any page depth, never OFFSET, since this table
 * keeps every event forever and is never pruned. The summary query is
 * always bounded by `days` for the same reason - an unbounded aggregate
 * over the whole history would be a full-table scan.
 */
export function useUsageRequestsAdmin(opts: {
  limit?: number;
  days?: Span;
  cursor?: string;
  userId?: string;
  model?: string;
  appId?: string;
  sessionId?: string;
}) {
  const { limit = 50, days = 7, cursor, userId, model, appId, sessionId } = opts;
  return useQuery({
    queryKey: [
      "usage", "requests", limit, spanKey(days), cursor ?? null,
      userId ?? null, model ?? null, appId ?? null, sessionId ?? null,
    ],
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(days));
      qs.set("limit", String(limit));
      if (cursor) qs.set("before", cursor);
      if (userId) qs.set("user_id", userId);
      if (model) qs.set("model", model);
      if (appId) qs.set("app_id", appId);
      if (sessionId) qs.set("session_id", sessionId);
      return api<UsageRequestsPageAdmin>(`/admin/usage/requests?${qs.toString()}`);
    },
    placeholderData: (prev) => prev,
  });
}


// ── Pivot table ───────────────────────────────────────────────────


export type UsagePivot = {
  row: string;
  col: string;
  value: string;
  days: number;
  row_keys: string[];
  col_keys: string[];
  row_totals: Record<string, number>;
  col_totals: Record<string, number>;
  cells: { row: string; col: string; value: number }[];
  grand_total: number;
  truncated: boolean;
  available_dims: string[];
  available_values: string[];
};

// ── Audit timeline ────────────────────────────────────────────────


export type AuditEvent = {
  ts: string | null;
  kind: "plan_change" | "model_modified" | "provider_modified" | string;
  subkind: string | null;
  actor_id: string | null;
  user_id: string | null;
  summary: string;
  details: Record<string, unknown>;
};

export type AuditTimeline = {
  days: number;
  limit: number;
  user_id: string | null;
  kinds: string[] | null;
  events: AuditEvent[];
  sources: Record<string, string>;
};

export function useAuditTimeline(opts: {
  days: number;
  limit: number;
  userId?: string;
  kinds?: string[];
}) {
  const { days, limit, userId, kinds } = opts;
  return useQuery({
    queryKey: ["audit", "timeline", days, limit, userId ?? null, (kinds ?? []).join(",")],
    queryFn: () => {
      const qs = new URLSearchParams({
        days: String(days),
        limit: String(limit),
      });
      if (userId) qs.set("user_id", userId);
      if (kinds && kinds.length > 0) qs.set("kinds", kinds.join(","));
      return api<AuditTimeline>(`/admin/audit/timeline?${qs.toString()}`);
    },
    refetchInterval: 60_000,
  });
}


// ── Re-cost compare matrix ───────────────────────────────────────


export type UsageCompareCandidate = {
  alias: string;
  provider: string | null;
  found: boolean;
  cost_usd: number | null;
  chat_cost_usd?: number;
  audio_cost_usd?: number;
  delta_usd: number | null;
  delta_pct: number | null;
};

export type UsageCompareAliases = {
  source: string;
  days: number;
  volume: {
    requests: number;
    transcriptions: number;
    prompt_tokens: number;
    completion_tokens: number;
    non_cached_input_tokens: number;
    cache_read_tokens: number;
    cache_write_tokens: number;
    audio_seconds: number;
    audio_minutes: number;
  };
  actual_cost_usd: number;
  candidates: UsageCompareCandidate[];
};

export function useUsageCompareAliases(opts: {
  source: string;
  candidates: string[];
  days: number;
  enabled?: boolean;
}) {
  const { source, candidates, days, enabled = true } = opts;
  return useQuery({
    queryKey: ["usage", "compare-aliases", source, candidates.join(","), days],
    queryFn: () => {
      const qs = new URLSearchParams({
        source,
        candidates: candidates.join(","),
        days: String(days),
      });
      return api<UsageCompareAliases>(
        `/admin/usage/compare-aliases?${qs.toString()}`,
      );
    },
    enabled: enabled && !!source && candidates.length > 0,
    // The page is parameterised, so a stale result on tab return is
    // fine — no auto refetch.
    staleTime: 60_000,
  });
}


export function useUsagePivot(opts: {
  row: string;
  col: string;
  value: string;
  days: Span;
  maxRows?: number;
  maxCols?: number;
  userId?: string;
  appId?: string;
}) {
  const { row, col, value, days, maxRows = 30, maxCols = 30, userId, appId } = opts;
  return useQuery({
    queryKey: ["usage", "pivot", row, col, value, spanKey(days), maxRows, maxCols, userId ?? null, appId ?? null],
    queryFn: () => {
      const qs = new URLSearchParams({
        row, col, value,
        max_rows: String(maxRows), max_cols: String(maxCols),
      });
      for (const [key, v] of new URLSearchParams(spanQuery(days))) qs.set(key, v);
      if (userId) qs.set("user_id", userId);
      if (appId) qs.set("app_id", appId);
      return api<UsagePivot>(`/admin/usage/pivot?${qs.toString()}`);
    },
    refetchInterval: 60_000,
    enabled: !!row && !!col && !!value && row !== col,
  });
}

export type SessionsQuery = {
  days: Span;
  userId?: string;
  appId?: string;
  q?: string;
  errorsOnly?: boolean;
  group?: "session" | "user";
  sort?: { key: string; dir: "asc" | "desc" };
  offset?: number;
  limit?: number;
};

export type SessionsPage = UsageSessionsList & {
  users?: (Omit<UsageSessionRow, "session_id"> & { sessions: number })[];
  has_more: boolean;
  offset: number;
};

/** One page of conversations, or of users, filtered, searched and sorted by the gateway over every session of the period. */
export function useSessionsPage(f: SessionsQuery) {
  return useQuery({
    queryKey: ["usage", "sessions-page", f],
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(f.days));
      qs.set("limit", String(f.limit ?? 50));
      qs.set("offset", String(f.offset ?? 0));
      if (f.userId) qs.set("user_id", f.userId);
      if (f.appId) qs.set("app_id", f.appId);
      if (f.q) qs.set("q", f.q);
      if (f.errorsOnly) qs.set("errors", "true");
      if (f.group === "user") qs.set("group", "user");
      if (f.sort) {
        qs.set("sort", f.sort.key);
        qs.set("order", f.sort.dir);
      }
      return api<SessionsPage>(`/admin/usage/sessions?${qs.toString()}`);
    },
    placeholderData: keepPreviousData,
    refetchInterval: 30_000,
  });
}

