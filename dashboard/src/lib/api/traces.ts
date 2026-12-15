import { useMutation, useQuery, useQueryClient, keepPreviousData } from "@tanstack/react-query";
import { api, GatewayApiError } from "./client";
import { spanKey, spanQuery, traceSpan, type Span } from "@/lib/period";

export type TraceSpan = {
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  service: string;
  name: string;
  start_ns: number;
  end_ns: number;
  status_code: number;
  status_message?: string;
  is_error: boolean;
  cost_usd: number;
  app_id?: string;
  session_id?: string;
  user_id?: string;
  attributes: Record<string, unknown>;
  events?: { name: string; time_ns: number; attributes?: Record<string, unknown> }[];
};

export type TraceSummary = {
  trace_id: string;
  name: string;
  service: string;
  app_id?: string;
  session_id?: string;
  user_id?: string;
  start_ns: number;
  end_ns: number;
  spans: number;
  errors: number;
  cost_usd: number;
};

export type TraceFilters = {
  appId?: string;
  sessionId?: string;
  userId?: string;
  tool?: string;
  toolFailed?: boolean;
  model?: string;
  errorText?: string;
  minCostUsd?: number;
  minDurationMs?: number;
  errorsOnly?: boolean;
  hours?: number;
  /** An interval to read instead of the last hours. */
  span?: Span;
  limit?: number;
  enabled?: boolean;
};

export type TracePage = { items: TraceSummary[]; has_more: boolean; next_cursor?: string; retention_days?: number };

/** The store answers 404 when the gateway runs without TIDE_GATEWAY_TRACES. */
export const tracesDisabled = (e: unknown) => e instanceof GatewayApiError && e.status === 404;

export function useTraces(f: TraceFilters, before?: string) {
  const qs = new URLSearchParams();
  if (f.appId) qs.set("app_id", f.appId);
  if (f.sessionId) qs.set("session_id", f.sessionId);
  if (f.userId) qs.set("user_id", f.userId);
  if (f.errorsOnly) qs.set("errors", "true");
  if (f.tool) qs.set("tool", f.tool);
  if (f.tool && f.toolFailed) qs.set("tool_failed", "true");
  if (f.model) qs.set("model", f.model);
  if (f.errorText) qs.set("error", f.errorText);
  if (f.minCostUsd) qs.set("min_cost", String(f.minCostUsd));
  if (f.minDurationMs) qs.set("min_duration_ms", String(f.minDurationMs));
  if (f.span) for (const [k, v] of new URLSearchParams(spanQuery(f.span))) qs.set(k, v);
  else if (f.hours) qs.set("hours", String(f.hours));
  qs.set("limit", String(f.limit ?? 50));
  if (before) qs.set("before", before);
  return useQuery({
    queryKey: ["traces", "list", f, before ?? ""],
    enabled: f.enabled ?? true,
    queryFn: () => api<TracePage>(`/admin/traces?${qs}`),
    placeholderData: keepPreviousData,
    refetchInterval: before ? false : 15_000,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}

export function useTrace(traceId: string) {
  return useQuery({
    queryKey: ["traces", "detail", traceId],
    queryFn: () => api<{ trace_id: string; spans: TraceSpan[]; truncated: boolean }>(`/admin/traces/${encodeURIComponent(traceId)}`),
    enabled: /^[0-9a-f]{32}$/.test(traceId),
    refetchInterval: (query) => {
      const spans = query.state.data?.spans ?? [];
      const last = spans.length ? Math.max(...spans.map((s) => s.end_ns)) / 1e6 : 0;
      return last && Date.now() - last < 60_000 ? 3_000 : false;
    },
    retry: (n, e) => !tracesDisabled(e) && !(e instanceof GatewayApiError && e.status === 404) && n < 2,
  });
}

export type CallContent = { input: string; output: string; input_bytes: number; output_bytes: number; truncated: boolean };

/** What one model call received and answered, when the gateway keeps it (TIDE_GATEWAY_TRACES_CONTENT). */
export function useCallContent(traceId: string, spanId: string, enabled: boolean) {
  return useQuery({
    queryKey: ["traces", "content", traceId, spanId],
    queryFn: () => api<CallContent>(`/admin/traces/${encodeURIComponent(traceId)}/content/${encodeURIComponent(spanId)}`),
    enabled: enabled && /^[0-9a-f]{32}$/.test(traceId) && /^[0-9a-f]{16}$/.test(spanId),
    retry: false,
    staleTime: Infinity,
  });
}

export type StepStats = {
  name: string;
  calls: number;
  errors: number;
  cost_usd: number;
  avg_ms: number;
  p50_ms: number;
  p95_ms: number;
  max_ms: number;
  top_errors: { message: string; count: number; trace_id: string; last_ns?: number }[];
};

/** The period a statistics answer covers, and the oldest moment the gateway still keeps traces for (0: forever). */
export type Covered = { hours: number; from_ns?: number; to_ns?: number; kept_from_ns?: number };

export type TraceStats = Covered & { tools: StepStats[]; models: StepStats[]; spans: number; complete: boolean };

/** Every tool and model call of the stored traces in the window, summed up per tool and per model. */
export function useTraceStats(when?: number | Span) {
  const span = when === undefined ? undefined : traceSpan(when);
  return useQuery({
    queryKey: ["traces", "stats", span ? spanKey(span) : ""],
    queryFn: () => api<TraceStats>(`/admin/traces/stats${span ? `?${spanQuery(span)}` : ""}`),
    refetchInterval: 60_000,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}


export type FailureCause = {
  kind: "tool" | "model" | "agent" | "runtime" | "reported";
  step: string;
  code: string;
  message: string;
  count: number;
  traces: number;
  sessions: number;
  users: number;
  first_ns: number;
  last_ns: number;
  per_day: Record<string, number>;
  recent_traces: string[];
  tried?: string;
  blocker?: string;
  needs?: string;
  reporter?: string;
  /** open, resolved, archived, or regressed: resolved, then failed again. */
  status: FailureStatus;
  status_note?: string;
  status_by?: string;
  status_ns?: number;
  /** Failures after status_ns. */
  since_status?: number;
  /** The fix linked when it was resolved: a pull request or commit. */
  status_fix?: string;
  /** For a resolved cause: failures a day before and after the fix, failures it avoided, and whether it held long enough to be verified. */
  rate_before?: number;
  rate_after?: number;
  avoided?: number;
  verified?: boolean;
  verified_ns?: number;
  history?: FailureEvent[];
};

export type FailureEvent = { status: "open" | "resolved" | "archived"; note?: string; fix?: string; changed_by: string; changed_ns: number };

/** Where the team stands: open causes, causes that came back, fixes being watched, fixes verified, and failures the fixes avoided. */
export type FailureSummary = { open: number; regressed: number; watching: number; verified: number; archived: number; avoided: number };

export type FailureStatus = "open" | "resolved" | "archived" | "regressed";

export type FailureOccurrence = {
  trace_id: string;
  span_id: string;
  start_ns: number;
  duration_ms: number;
  error: string;
  user_id: string;
  app_id: string;
  session_id: string;
  conversation: string;
  agent: string;
  sub_agent: boolean;
  model: string;
  call_id: string;
  request_span_id: string;
  next_span_id: string;
};

export type OccurrencePage = { items: FailureOccurrence[]; next_before?: string; content_kept: boolean };

/** One page of the failed steps of a cause, newest first, optionally for one user or conversation. */
export function useFailureOccurrences(c: Pick<FailureCause, "kind" | "step" | "code" | "message">, when: number | Span, opts: { before?: string; user?: string; session?: string; limit?: number }) {
  const p = new URLSearchParams(spanQuery(traceSpan(when)));
  for (const [k, v] of Object.entries({ kind: c.kind, step: c.step, code: c.code, message: c.message, limit: String(opts.limit ?? 10) })) p.set(k, v);
  if (opts.before) p.set("before", opts.before);
  if (opts.user) p.set("user_id", opts.user);
  if (opts.session) p.set("session", opts.session);
  return useQuery({
    queryKey: ["traces", "failures", "occurrences", p.toString()],
    queryFn: () => api<OccurrencePage>(`/admin/traces/failures/occurrences?${p.toString()}`),
    placeholderData: (prev) => prev,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}

/** Every failed step of the window, grouped by what failed, its code and its message. */
export function useTraceFailures(when?: number | Span, enabled = true) {
  const span = when === undefined ? undefined : traceSpan(when);
  return useQuery({
    queryKey: ["traces", "failures", span ? spanKey(span) : ""],
    enabled,
    queryFn: () => api<Covered & { causes: FailureCause[]; summary?: FailureSummary; spans: number; complete: boolean }>(`/admin/traces/failures${span ? `?${spanQuery(span)}` : ""}`),
    refetchInterval: 60_000,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}

/** Marks a cause of the failures resolved (with a note, such as the fix), archived, or open again. */
export function useSetFailureState() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (b: Pick<FailureCause, "kind" | "step" | "code" | "message"> & { status: "open" | "resolved" | "archived"; note?: string; fix?: string }) =>
      api<{ status: FailureStatus; note?: string; changed_by?: string; changed_ns?: number }>("/admin/traces/failures/state", { method: "PUT", body: b }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["traces", "failures"] }),
  });
}

export type TrendPoint = { at_ns: number; calls: number; errors: number };
export type NameCount = { name: string; count: number; trace_id?: string };

export type ToolUsage = {
  name: string;
  kind: "tool" | "discovery";
  calls: number;
  direct: number;
  via_discovery: number;
  share: number;
  turns: number;
  turn_share: number;
  sessions: number;
  users: number;
  per_turn_avg: number;
  per_turn_max: number;
  per_turn_max_trace?: string;
  loop_turns: number;
  errors: number;
  error_rate: number;
  retried_after_failure: number;
  recovered_after_failure: number;
  declined: number;
  pending: number;
  interrupted: number;
  /** What the tool's calls added to the next model call's input, as the provider counted it: measured one by one for calls that ran alone, only as a group otherwise. */
  next_input: { measured: number; grouped: number; avg: number; p50: number; p95: number; max: number; total: number; share: number; max_trace?: string; sizes: number[] };
  latency: { avg: number; p50: number; p95: number; max: number; total: number; share: number; slowest_trace?: string; approval_wait: number };
  error_groups: { message: string; count: number; trace_id: string; last_ns?: number }[];
  before: NameCount[];
  after: NameCount[];
  trend: TrendPoint[];
  first_ns: number;
  last_ns: number;
  recent_traces: string[];
};

export type ToolFinding = { severity: "high" | "medium" | "info"; kind: string; tool?: string; title: string; detail: string; trace_id?: string };

export type ToolInsights = {
  hours: number;
  from_ns?: number;
  to_ns?: number;
  kept_from_ns?: number;
  app_id?: string;
  spans: number;
  complete: boolean;
  bucket: "hour" | "day";
  turns: number;
  turns_with_tools: number;
  calls: number;
  errors: number;
  /** What the tool rounds added to the next model calls' input, as the provider counted it, over every measured round. */
  next_input_tokens: number;
  tool_ms: number;
  calls_per_turn: number;
  trend: TrendPoint[];
  tools: ToolUsage[];
  discovery: {
    searches: number;
    search_turns: number;
    searches_per_turn: number;
    executes: number;
    execute_errors: number;
    reached: NameCount[];
    queries: { query: string; count: number; trace_id: string }[];
    unknown_tools: NameCount[];
  };
  findings: ToolFinding[];
};

/** How the agents use each tool in the window, for one app or all of them, with what deserves a look first. */
export function useToolInsights(when: number | Span, appId?: string, enabled = true) {
  const span = traceSpan(when);
  return useQuery({
    queryKey: ["traces", "tools", spanKey(span), appId ?? ""],
    enabled,
    queryFn: () => {
      const qs = new URLSearchParams(spanQuery(span));
      if (appId) qs.set("app_id", appId);
      return api<ToolInsights>(`/admin/traces/tools?${qs}`);
    },
    refetchInterval: 60_000,
    retry: (n, e) => !tracesDisabled(e) && n < 2,
  });
}
